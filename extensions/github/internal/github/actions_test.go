package github

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/github/internal/connector"
)

func fakeWrites(t *testing.T) (*Connector, *[]string, *int) {
	var mu sync.Mutex
	var posted []string
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits++
		mu.Unlock()
		switch {
		case r.Method == http.MethodPost:
			b, _ := io.ReadAll(r.Body)
			mu.Lock()
			posted = append(posted, r.URL.Path+" "+string(b))
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":9001,"html_url":"https://github.com/example-org/example-repo/pull/12#x"}`))
		case r.URL.Path == "/repos/example-org/example-repo/issues/12":
			_, _ = w.Write([]byte(`{"title":"Add the example"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	c := New(Config{Auth: AuthConfig{FromMachine: "mac"}}, "Mac", (&machine{tokens: []string{oldToken}}).fetch)
	c.api = srv.URL
	return c, &posted, &hits
}

func TestWholeID(t *testing.T) {
	if got := wholeID(json.RawMessage(" 1234567\n")); got != "1234567" {
		t.Fatalf("wholeID(whitespace-padded) = %q, want 1234567", got)
	}
	for _, badID := range []string{"+123", "0123", `"123"`, "0", "-1"} {
		if got := wholeID(json.RawMessage(badID)); got != "" {
			t.Fatalf("wholeID(%q) = %q, want empty", badID, got)
		}
	}
}

func TestWritesDescribeTheCardAndPost(t *testing.T) {
	c, posted, _ := fakeWrites(t)
	ctx := context.Background()
	if names := []string{c.Actions()[0].Name, c.Actions()[1].Name}; names[0] != "github_comment" || names[1] != "github_review" {
		t.Fatalf("%v", names)
	}

	comment := json.RawMessage(`{"repo":"example-org/example-repo","number":12,"body":"看过了，可以合。"}`)
	act, card, _ := c.Describe(ctx, "github_comment", comment)
	if card != "在 GitHub 上评论 example-org/example-repo#12「Add the example」：\n\n看过了，可以合。" ||
		act.Visible != "example-org/example-repo 仓库能看到的所有人（公开仓库是所有人）" {
		t.Fatalf("card %q, visible %q", card, act.Visible)
	}
	if out, err := c.Do(ctx, "github_comment", comment); err != nil || !strings.Contains(out.Text, "Commented on example-org/example-repo#12") || out.MessageRef != "9001" {
		t.Fatalf("%+v %v", out, err)
	}

	approve := json.RawMessage(`{"repo":"example-org/example-repo","number":12,"event":"APPROVE"}`)
	if _, card, _ := c.Describe(ctx, "github_review", approve); !strings.HasPrefix(card, "【批准】在 GitHub 上批准（approve）这个 PR：example-org/example-repo#12") {
		t.Fatalf("approve card %q", card)
	}
	if out, err := c.Do(ctx, "github_review", approve); err != nil || out.MessageRef != "" {
		t.Fatalf("submitted review must not expose a recall ref: %+v %v", out, err)
	}
	want := []string{`/repos/example-org/example-repo/issues/12/comments {"body":"看过了，可以合。"}`, `/repos/example-org/example-repo/pulls/12/reviews {"event":"APPROVE"}`}
	if strings.Join(*posted, "\n") != strings.Join(want, "\n") {
		t.Fatalf("posted\n%s", strings.Join(*posted, "\n"))
	}

	// Offline (GitHub does not answer the title): the card still says where and what.
	other := json.RawMessage(`{"repo":"example-org/other","number":3,"event":"REQUEST_CHANGES","body":"请补测试"}`)
	if _, card, _ := c.Describe(ctx, "github_review", other); card != "在 GitHub 上要求修改（request changes）example-org/other#3：\n\n请补测试" {
		t.Fatalf("card %q", card)
	}
}

func TestBadWritesPostNothing(t *testing.T) {
	c, posted, _ := fakeWrites(t)
	for _, tc := range []struct{ name, args string }{
		{"github_comment", `{"repo":"example-org/example-repo","number":12,"body":"  "}`},
		{"github_comment", `{"repo":"../x","number":12,"body":"x"}`},
		{"github_comment", `{"chat":"example-org/example-repo#12","repo":"example-org/other","number":12,"body":"x"}`},
		{"github_review", `{"repo":"example-org/example-repo","number":12,"event":"MERGE"}`},
		{"github_review", `{"repo":"example-org/example-repo","number":12,"event":"REQUEST_CHANGES"}`},
	} {
		if _, err := c.Do(context.Background(), tc.name, json.RawMessage(tc.args)); err == nil {
			t.Errorf("%s %s ran", tc.name, tc.args)
		}
	}
	if len(*posted) != 0 {
		t.Fatalf("posted %v", *posted)
	}
}

// Describe refuses arguments it cannot parse before the user is asked: no card, and GitHub is never contacted.
func TestDescribeRefusesBadWrites(t *testing.T) {
	for _, tc := range []struct{ name, args string }{
		{"github_comment", `{"repo":"../x","number":12,"body":"x"}`},
		{"github_comment", `{"chat":"example-org/example-repo#12","repo":"example-org/other","number":12,"body":"x"}`},
		{"github_comment", `{"repo":"example-org/example-repo","number":12,"body":"  "}`},
		{"github_review", `{"repo":"example-org/example-repo","number":12,"event":"MAYBE"}`},
	} {
		t.Run(tc.name+" "+tc.args, func(t *testing.T) {
			c, posted, hits := fakeWrites(t)
			act, card, err := c.Describe(context.Background(), tc.name, json.RawMessage(tc.args))
			if err == nil {
				t.Fatalf("Describe %s %s refused nothing", tc.name, tc.args)
			}
			if act != (connector.Action{}) || card != "" {
				t.Fatalf("Describe %s %s gave card %q for %+v despite error %v", tc.name, tc.args, card, act, err)
			}
			if *hits != 0 || len(*posted) != 0 {
				t.Fatalf("Describe %s %s reached the server: %d requests, posted %v", tc.name, tc.args, *hits, *posted)
			}
		})
	}
}

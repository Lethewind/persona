package github

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/github/internal/archive"
	"github.com/nwverse/persona-extensions/extensions/github/internal/connector"
	"github.com/nwverse/persona-extensions/extensions/github/internal/proto"
)

// The assistant's writes (prompts/mcp/github): they go through the hub's gate, by default the user allows each one
// on the phone, so Describe writes the card: where, what, who will see it.

var actionTools = []string{"github_comment", "github_review"}

func (c *Connector) Actions() []proto.Tool {
	if !c.canWrite() {
		return nil
	}
	out := make([]proto.Tool, 0, len(actionTools))
	for _, n := range actionTools {
		t := toolPrompt(n)
		out = append(out, proto.Tool{Name: t.Name, Description: t.Description, InputSchema: t.InputSchema})
	}
	return out
}

type writeArgs struct {
	Repo   string `json:"repo"`
	Number int    `json:"number"`
	Body   string `json:"body"`
	Event  string `json:"event"`
	// The thread page's reply (POST /api/v1/connectors/github/thread/reply): {chat: "owner/repo#12", text}.
	Chat string `json:"chat"`
	Text string `json:"text"`
}

func (a writeArgs) ref() string { return fmt.Sprintf("%s#%d", a.Repo, a.Number) }

func parseWrite(name string, args json.RawMessage) (writeArgs, error) {
	var a writeArgs
	if name != "github_comment" && name != "github_review" {
		return a, fmt.Errorf("unknown tool %s", name)
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return a, fmt.Errorf("invalid arguments: %v", err)
	}
	a.Repo = strings.TrimSpace(a.Repo)
	a.Event = strings.TrimSpace(a.Event)
	a.Chat = strings.TrimSpace(a.Chat)
	if a.Chat != "" {
		repo, number, ok := archive.CanonicalThread(a.Chat, ValidRepo)
		if !ok {
			return a, fmt.Errorf("chat must be owner/name#<number>")
		}
		if (a.Repo != "" && a.Repo != repo) || (a.Number != 0 && a.Number != number) {
			return a, fmt.Errorf("chat and repo/number disagree")
		}
		a.Repo, a.Number = repo, number
	}
	if a.Body == "" {
		a.Body = a.Text
	}
	a.Body = strings.TrimSpace(a.Body)
	switch {
	case !validRepo(a.Repo) || a.Number <= 0:
		return a, fmt.Errorf("repo must be owner/name and number a PR / issue number")
	case name == "github_comment" && a.Body == "":
		return a, fmt.Errorf("body is required")
	case name == "github_review" && a.Event != "APPROVE" && a.Event != "REQUEST_CHANGES" && a.Event != "COMMENT":
		return a, fmt.Errorf("event must be APPROVE, REQUEST_CHANGES or COMMENT")
	case name == "github_review" && a.Event != "APPROVE" && a.Body == "":
		return a, fmt.Errorf("body is required to %s", strings.ToLower(strings.ReplaceAll(a.Event, "_", " ")))
	}
	return a, nil
}

// Describe is the phone's card: the action, the PR / issue (with its title when GitHub answers quickly), the full
// text. Arguments it cannot parse are refused before the user is asked, the same way Do refuses them.
func (c *Connector) Describe(ctx context.Context, name string, args json.RawMessage) (connector.Action, string, error) {
	a, err := parseWrite(name, args)
	if err != nil {
		return connector.Action{}, "", err
	}
	where := a.ref()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var it struct {
		Title string `json:"title"`
	}
	if _, err := c.Get(ctx, fmt.Sprintf("/repos/%s/issues/%d", a.Repo, a.Number), &it); err == nil && it.Title != "" {
		where += "「" + it.Title + "」"
	}
	act := connector.Action{Name: name, Visible: a.Repo + " 仓库能看到的所有人（公开仓库是所有人）"}
	var head string
	switch {
	case name == "github_comment":
		head = "在 GitHub 上评论 " + where
	case a.Event == "APPROVE":
		head = "【批准】在 GitHub 上批准（approve）这个 PR：" + where
	case a.Event == "REQUEST_CHANGES":
		head = "在 GitHub 上要求修改（request changes）" + where
	default:
		head = "在 GitHub 上评审（comment）" + where
	}
	if a.Body == "" {
		return act, head, nil
	}
	return act, head + "：\n\n" + a.Body, nil
}

// Do posts it (only once the gate let it through). A missing or unreadable comment id must not turn a successful
// write into a retry.
func (c *Connector) Do(ctx context.Context, name string, args json.RawMessage) (connector.WriteResult, error) {
	a, err := parseWrite(name, args)
	if err != nil {
		return connector.WriteResult{}, err
	}
	var out struct {
		ID      json.RawMessage `json:"id"`
		HTMLURL string          `json:"html_url"`
	}
	switch name {
	case "github_comment":
		body, _ := json.Marshal(map[string]string{"body": a.Body})
		if _, _, err := c.request(ctx, http.MethodPost, fmt.Sprintf("/repos/%s/issues/%d/comments", a.Repo, a.Number), nil, body, &out); err != nil {
			return connector.WriteResult{}, err
		}
		c.forget(a.Repo, a.Number)
		return connector.WriteResult{Text: "Commented on " + a.ref() + ": " + out.HTMLURL, MessageRef: wholeID(out.ID)}, nil
	case "github_review":
		req := map[string]string{"event": a.Event}
		if a.Body != "" {
			req["body"] = a.Body
		}
		body, _ := json.Marshal(req)
		if _, _, err := c.request(ctx, http.MethodPost, fmt.Sprintf("/repos/%s/pulls/%d/reviews", a.Repo, a.Number), nil, body, &out); err != nil {
			return connector.WriteResult{}, err
		}
		c.forget(a.Repo, a.Number)
		// A submitted review is not a single deletable comment, so it has no recall message ref.
		return connector.WriteResult{Text: "Review (" + a.Event + ") submitted on " + a.ref() + ": " + out.HTMLURL}, nil
	}
	return connector.WriteResult{}, fmt.Errorf("unknown tool %s", name)
}

// wholeID is an id GitHub answered as a positive whole number, in decimal; "" for anything else (none, a string, a
// fraction, an object, one past int64): no message ref, not an error.
func wholeID(raw json.RawMessage) string {
	s := strings.TrimSpace(string(raw))
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n <= 0 || strconv.FormatInt(n, 10) != s {
		return ""
	}
	return s
}

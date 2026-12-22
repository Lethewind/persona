package archive

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/github/internal/ghwire"
)

// A thread's state in the knowledge base (#9427, docs/assistant/knowledge.md "Chat state and finished projects"): a
// merge, close or reopen moves a thread's updated_at but adds no comment, so every chat the archive sends carries the
// thread's state, and a change of state since the one last sent adds one line to the chat, which its summary and its
// projects then follow.

// archiveState is a thread's state as the knowledge base records it (open, merged, closed) and
// since when (zero: unknown, an open thread never closed).
func archiveState(it Issue) (ghwire.ThreadState, time.Time) {
	switch {
	case it.PullRequest != nil && it.PullRequest.MergedAt != nil:
		return ghwire.ThreadMerged, it.PullRequest.MergedAt.UTC()
	case it.State == "closed":
		if it.ClosedAt != nil {
			return ghwire.ThreadClosed, it.ClosedAt.UTC()
		}
		return ghwire.ThreadClosed, it.UpdatedAt.UTC()
	}
	return ghwire.ThreadOpen, time.Time{}
}

// archiveStateLine is the line a change of state from prev ("" open, or never seen ended) adds, if any: a thread merged
// or closed, or reopened after it had ended, at the state's time (for a reopen, the thread's update). Its ID is the
// state and that time, so a replay or a cursor that starts over sends the same line, which the knowledge base keeps
// once.
func archiveStateLine(it Issue, prev ghwire.ThreadState) (ghwire.ArchiveMessage, bool) {
	state, at := archiveState(it)
	if state == prev {
		return ghwire.ArchiveMessage{}, false
	}
	var text string
	switch state {
	case ghwire.ThreadMerged:
		text = "（状态）已合并" // i18n-ignore: archive data, as the review lines
	case ghwire.ThreadClosed:
		text = "（状态）已关闭" // i18n-ignore: archive data
	default:
		if prev != ghwire.ThreadMerged && prev != ghwire.ThreadClosed {
			return ghwire.ArchiveMessage{}, false // open, and never seen ended: nothing happened
		}
		at = it.UpdatedAt.UTC()
		text = "（状态）重新打开" // i18n-ignore: archive data
	}
	return ghwire.ArchiveMessage{ID: ghwire.ArchiveMessageID(fmt.Sprintf("state-%s-%d", state, at.Unix())), SenderName: "GitHub", Type: ghwire.ArchiveSystem, Text: text, At: at}, true
}

// archiveChat is the knowledge-base chat of thread it, with its state.
func archiveChat(it Issue) ghwire.ArchiveChat {
	kind := ghwire.ArchiveIssue
	if it.PullRequest != nil {
		kind = ghwire.ArchivePullRequest
	}
	owner, name, _ := strings.Cut(it.Repo(), "/")
	state, at := archiveState(it)
	return ghwire.ArchiveChat{ID: ghwire.ChatID(fmt.Sprintf("%s-%s-%d", owner, name, it.Number)), Name: fmt.Sprintf("%s#%d %s", name, it.Number, it.Title),
		Kind: kind, UpdatedAt: it.UpdatedAt, State: state, StateAt: at, SourceURL: it.HTMLURL}
}

// errArchiveMoved: GitHub answered with another thread than the one asked (a repository renamed or an issue moved).
var errArchiveMoved = errors.New("GitHub returned a different archive thread")

// archiveIssue reads one thread by its repository ("owner/name") and number; code is GitHub's status, h its answer's
// headers.
func (c *Archive) archiveIssue(ctx context.Context, repo string, number int) (it Issue, code int, h http.Header, err error) {
	owner, name, _ := strings.Cut(repo, "/")
	path := fmt.Sprintf("/repos/%s/%s/issues/%d", url.PathEscape(owner), url.PathEscape(name), number)
	if code, h, err = c.request(ctx, http.MethodGet, path, nil, &it); err != nil {
		return it, code, h, err
	}
	if it.Number != number || !strings.EqualFold(it.Repo(), repo) || it.UpdatedAt.IsZero() {
		return it, code, h, errArchiveMoved
	}
	return it, code, h, nil
}

// archiveGone says whether a failed read of one thread is for good: GitHub answered with another thread, or refused
// it (gone, out of reach, a request it can't take) other than for a rate limit, a lapsed sign-in or a timeout, which a
// later call retries.
func archiveGone(code int, h http.Header, err error) bool {
	if errors.Is(err, errArchiveMoved) {
		return true
	}
	if code < 400 || code >= 500 || RateLimited(h, err) {
		return false
	}
	return code != http.StatusUnauthorized && code != http.StatusRequestTimeout && code != http.StatusTooManyRequests
}

// archiveRecheckQueue queues, once, the threads a cursor from before states were reported knows, so each is read once
// (archiveRecheck) and a pull request merged before then is recorded too. A cursor that knows no thread queues
// nothing and stays as it is; Changes marks it Rechecked when a call ends well.
func archiveRecheckQueue(cur *ArchiveCursor) {
	if cur.Rechecked || len(cur.Threads) == 0 {
		return
	}
	seen := make(map[string]bool, len(cur.Recheck))
	for _, t := range cur.Recheck {
		seen[t] = true
	}
	for t := range cur.Threads {
		if !seen[t] {
			seen[t] = true
			cur.Recheck = append(cur.Recheck, t)
		}
	}
	sort.Strings(cur.Recheck)
	cur.Rechecked = true
}

// noteArchiveState keeps thread's state in the cursor: only an ended one, so open threads (most) cost no room;
// "" reads as open, or never seen ended.
func noteArchiveState(cur *ArchiveCursor, thread string, it Issue) {
	state, _ := archiveState(it)
	if state == ghwire.ThreadOpen {
		delete(cur.States, thread)
		return
	}
	if cur.States == nil {
		cur.States = map[string]ghwire.ThreadState{}
	}
	cur.States[thread] = state
}

// archiveRecheck reads the state of up to limit queued threads, one request each, and returns the chats whose state
// it sends; limited: it stopped for a rate limit, the thread still first in the queue, to be read once the limit lifts.
// A thread that can't be read for good (archiveGone, or a name the cursor holds wrongly) leaves the queue without a
// state, so it never holds the archive up; any other failure ends the call, to be tried again.
func (c *Archive) archiveRecheck(ctx context.Context, cur *ArchiveCursor, limit int) (batches []ghwire.ArchiveBatch, n int, limited bool, err error) {
	for len(cur.Recheck) > 0 && n < limit {
		if c.ratesLow() {
			return batches, n, true, nil
		}
		if err := ctx.Err(); err != nil {
			return batches, n, false, err
		}
		thread := cur.Recheck[0]
		repo, num, _ := strings.Cut(thread, "#")
		number, numErr := strconv.Atoi(num)
		if validArchiveRepo(repo) && numErr == nil && number > 0 && strconv.Itoa(number) == num {
			n++
			it, code, h, readErr := c.archiveIssue(ctx, repo, number)
			switch {
			case readErr == nil:
				var msgs []ghwire.ArchiveMessage
				if line, ok := archiveStateLine(it, cur.States[thread]); ok {
					msgs = append(msgs, line)
				}
				batches = append(batches, ghwire.ArchiveBatch{Chat: archiveChat(it), Messages: msgs})
				noteArchiveState(cur, thread, it)
			case RateLimited(h, readErr) || c.ratesLow():
				return batches, n, true, nil
			case archiveGone(code, h, readErr):
			default:
				return batches, n, false, readErr
			}
		}
		cur.Recheck = cur.Recheck[1:]
	}
	return batches, n, false, nil
}

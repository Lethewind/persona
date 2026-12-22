package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/nwverse/persona-extensions/extensions/github/internal/archive"
	"github.com/nwverse/persona-extensions/extensions/github/internal/connector"
)

const (
	recallTimeout      = 30 * time.Second
	recallProbeTimeout = 5 * time.Second
)

// CanRecall: a comment can be deleted at any age; a submitted review cannot be taken back by deleting its body.
func (c *Connector) CanRecall(action string) bool {
	return action == "github_comment" && c.canWrite()
}

// Recall deletes exactly the issue comment id recorded for the sent message. Only 204 confirms deletion. A 404 is
// probed because GitHub uses the same status for a missing comment, an invisible repository and a delete it refuses.
func (c *Connector) Recall(ctx context.Context, action, ref string, target json.RawMessage) error {
	if action != "github_comment" {
		return fmt.Errorf("%w: GitHub deletes a comment, not a submitted review (%s)", connector.ErrRecallCannot, action)
	}
	if !c.canWrite() {
		return fmt.Errorf("%w: %v", connector.ErrRecallUnavailable, errWritePermission)
	}
	repo, number, err := recallTarget(target)
	if err != nil {
		return fmt.Errorf("%w: %v", connector.ErrRecallCannot, err)
	}
	id, err := strconv.ParseInt(ref, 10, 64)
	if err != nil || id <= 0 || strconv.FormatInt(id, 10) != ref {
		return fmt.Errorf("%w: the ledger row has no comment id that GitHub could have given", connector.ErrRecallCannot)
	}
	ctx, cancel := context.WithTimeout(ctx, recallTimeout)
	defer cancel()
	code, _, err := c.request(ctx, http.MethodDelete, commentPath(repo, id), nil, nil, nil)
	switch {
	case err == nil && code == http.StatusNoContent:
		return nil
	case err == nil:
		return fmt.Errorf("%w: GitHub answered %d, not 204", connector.ErrRecallUnknown, code)
	case code == http.StatusNotFound:
		return c.recallGone(ctx, repo, number, id, err)
	case code >= 500:
		return fmt.Errorf("%w: %v", connector.ErrRecallUnknown, err)
	case code == http.StatusUnauthorized:
		return fmt.Errorf("%w: %w", connector.ErrRecallUnavailable, err)
	case code != 0:
		return err
	case recallBeforeSending(err):
		return fmt.Errorf("%w: %w", connector.ErrRecallUnavailable, err)
	default:
		return fmt.Errorf("%w: %v", connector.ErrRecallUnknown, err)
	}
}

func recallBeforeSending(err error) bool {
	return errors.Is(err, ErrAccountChanged) || errors.Is(err, errUnauthorized) ||
		errors.Is(err, errNoDeviceLogin) || errors.Is(err, ErrNotSignedIn) || errors.Is(err, ErrNoMachine) ||
		errors.Is(err, ErrOffline) || errors.Is(err, ErrNoGh) || errors.Is(err, ErrNotGranted) ||
		errors.Is(err, ErrHubTooOld) || errors.Is(err, ErrNodeTooOld) || errors.Is(err, errBadProxy) ||
		errors.Is(err, errWritePermission)
}

func commentPath(repo string, id int64) string {
	return fmt.Sprintf("/repos/%s/issues/comments/%d", repo, id)
}

// recallGone distinguishes a comment that is known to be gone from one the token cannot delete. A 404 does not
// delete anything, so a refusal here remains an ordinary refusal rather than an unknown outcome.
func (c *Connector) recallGone(ctx context.Context, repo string, number int, id int64, notFound error) error {
	unknown := func(why string, err error) error {
		return fmt.Errorf("GitHub says the comment is not there, but %s (%v): %w", why, err, notFound)
	}
	look := func(path string) (int, error) {
		ctx, cancel := context.WithTimeout(ctx, recallProbeTimeout)
		defer cancel()
		code, _, err := c.request(ctx, http.MethodGet, path, nil, nil, nil)
		return code, err
	}
	code, err := look(commentPath(repo, id))
	switch {
	case err == nil && code == http.StatusOK:
		return fmt.Errorf("GitHub would not delete the comment and it is still there: %w", notFound)
	case code != http.StatusNotFound:
		return unknown("it could not be looked up to tell", err)
	}
	code, err = look(fmt.Sprintf("/repos/%s/issues/%d", repo, number))
	if (err != nil || code != http.StatusOK) && code != http.StatusGone {
		return unknown(fmt.Sprintf("%s#%d cannot be read to tell whether the comment was deleted", repo, number), err)
	}
	return nil
}

// recallTarget accepts exactly one {"ref":"owner/name#12"} object with canonical repository and positive number.
func recallTarget(raw json.RawMessage) (string, int, error) {
	var t struct {
		Ref string `json:"ref"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if dec.Decode(&t) == nil && dec.Decode(&struct{}{}) == io.EOF {
		if repo, n, ok := archive.CanonicalThread(t.Ref, ValidRepo); ok {
			return repo, n, nil
		}
	}
	return "", 0, errors.New("the ledger row does not say which repository and issue the comment is on")
}

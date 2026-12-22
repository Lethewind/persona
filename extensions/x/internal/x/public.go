package x

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
)

var errPublicBudget = errors.New("X daily read budget reached; raise daily_post_budget or try tomorrow")

func normalizeHandle(raw string) (string, error) {
	handle := strings.TrimPrefix(strings.TrimSpace(raw), "@")
	if !validUsername(handle) {
		return "", errors.New("username must contain 1–15 letters, digits or underscores")
	}
	return strings.ToLower(handle), nil
}

// publicUser caches the paid user lookup in syncState, saved with the posts and budget.
func (c *Connector) publicUser(ctx context.Context, k Keys, handle string, gen int) (apiUser, error) {
	c.mu.Lock()
	if user, ok := c.state.Users[handle]; ok {
		c.mu.Unlock()
		return user, nil
	}
	if c.budgetLeftLocked() < 1 {
		c.mu.Unlock()
		return apiUser{}, errPublicBudget
	}
	c.reserved++
	c.mu.Unlock()
	var out oneUser
	err := c.api.get(ctx, k, "/2/users/by/username/"+url.PathEscape(handle), url.Values{"user.fields": {followFields}}, &out)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reserved--
	if gen != c.gen {
		return apiUser{}, errSignedOut
	}
	if err != nil {
		return apiUser{}, err
	}
	if out.Data == nil || !validID(out.Data.ID) {
		return apiUser{}, errNotFound
	}
	c.spendLocked(1)
	if c.state.Users == nil {
		c.state.Users = map[string]apiUser{}
	}
	c.state.Users[handle] = *out.Data
	return *out.Data, nil
}

// publicPage reserves the maximum expanded resource cost before any paid post read.
func (c *Connector) publicPage(ctx context.Context, k Keys, path string, q url.Values, most, least, gen int) (*tweetsPage, error) {
	c.mu.Lock()
	n := pageSize(c.budgetLeftLocked(), min(max(most, least), 100), least)
	held := c.reserveLocked(n)
	c.mu.Unlock()
	if n == 0 {
		return nil, errPublicBudget
	}
	q.Set("max_results", strconv.Itoa(n))
	var page tweetsPage
	err := c.api.get(ctx, k, path, q, &page)
	c.mu.Lock()
	if err != nil {
		c.settleLocked(held, 0)
	} else if gen != c.gen {
		c.reserved -= held
		err = errSignedOut
	} else {
		c.settleLocked(held, page.resources())
		c.ingestLocked(page, FeedAccounts)
	}
	c.mu.Unlock()
	if saveErr := c.save(gen); err == nil {
		err = saveErr
	}
	if err != nil {
		return nil, err
	}
	return &page, nil
}

func (c *Connector) syncAccounts(ctx context.Context, k Keys, gen int) error {
	seen := map[string]bool{}
	for _, raw := range c.cfg.Handles {
		handle, err := normalizeHandle(raw)
		if err != nil {
			return err
		}
		if seen[handle] {
			continue
		}
		seen[handle] = true
		user, err := c.publicUser(ctx, k, handle, gen)
		if err != nil {
			return err
		}
		ref := func(st *syncState) cursorRef {
			if st.Authors == nil {
				st.Authors = map[string]*authorCursor{}
			}
			if st.Authors[handle] == nil {
				st.Authors[handle] = &authorCursor{}
			}
			cursor := st.Authors[handle]
			return cursorRef{&cursor.Since, &cursor.GapTop, &cursor.GapUntil}
		}
		err = c.readNewest(gen, homePagesMost, ref, func(since, until, token string) (*tweetsPage, error) {
			q := postQuery()
			if since != "" {
				q.Set("since_id", since)
			} else {
				q.Set("start_time", c.now().Add(-c.cfg.retention()).UTC().Format(time.RFC3339))
			}
			if until != "" {
				q.Set("until_id", until)
			}
			if token != "" {
				q.Set("pagination_token", token)
			}
			page, err := c.publicPage(ctx, k, "/2/users/"+user.ID+"/tweets", q, 100, 5, gen)
			if errors.Is(err, errPublicBudget) {
				return nil, nil
			}
			return page, err
		})
		if err != nil {
			return err
		}
	}
	c.apply(gen, func() { c.state.FeedAt = c.now() })
	return nil
}

func (c *Connector) publicPageText(page *tweetsPage) string {
	var b strings.Builder
	b.WriteString(untrustedNote + "\n")
	c.mu.Lock()
	posts := make([]Post, 0, len(page.Data))
	for _, tweet := range page.Data {
		if p, ok := c.posts[tweet.ID]; ok {
			posts = append(posts, p)
		}
	}
	c.mu.Unlock()
	for _, p := range posts {
		c.postBlock(&b, p)
		b.WriteByte('\n')
	}
	if len(posts) == 0 {
		b.WriteString("No posts returned.\n")
	}
	return b.String()
}

func (c *Connector) userPostsText(ctx context.Context, raw string, limit int) (string, error) {
	handle, err := normalizeHandle(raw)
	if err != nil {
		return "", err
	}
	c.mu.Lock()
	k, gen := c.keys, c.gen
	c.mu.Unlock()
	if !k.complete() {
		return "", errNeedsXAPI
	}
	user, err := c.publicUser(ctx, k, handle, gen)
	if err != nil {
		return "", toolError(err, c)
	}
	if limit <= 0 {
		limit = 10
	}
	page, err := c.publicPage(ctx, k, "/2/users/"+user.ID+"/tweets", postQuery(), limit, 5, gen)
	if err != nil {
		return "", toolError(err, c)
	}
	return fmt.Sprintf("%s @%s (https://x.com/%s)\n", user.Name, user.Username, user.Username) + c.publicPageText(page), nil
}

func (c *Connector) bookmarksText(ctx context.Context, limit int) (string, error) {
	c.mu.Lock()
	k, me, gen := c.keys, c.me, c.gen
	c.mu.Unlock()
	if !k.oauth2() {
		return "", errors.New("x_bookmarks requires OAuth 2.0 user authorization with bookmark.read. Select OAuth 2.0 in X extension settings and sign in again")
	}
	if limit <= 0 {
		limit = 10
	}
	page, err := c.publicPage(ctx, k, "/2/users/"+me.ID+"/bookmarks", postQuery(), limit, 5, gen)
	if err != nil {
		return "", toolError(err, c)
	}
	return c.publicPageText(page), nil
}

func (c *Connector) searchAPI(ctx context.Context, a searchArgs) (string, error) {
	query := a.Query
	if len(a.Handles) > 0 {
		parts := make([]string, 0, len(a.Handles))
		for _, raw := range a.Handles {
			handle, err := normalizeHandle(raw)
			if err != nil {
				return "", err
			}
			parts = append(parts, "from:"+handle)
		}
		query = "(" + query + ") (" + strings.Join(parts, " OR ") + ")"
	}
	q := postQuery()
	q.Set("query", query)
	for key, value := range map[string]string{"start_time": a.From, "end_time": a.To} {
		if value != "" {
			date, err := time.Parse("2006-01-02", value)
			if err != nil {
				return "", err
			}
			q.Set(key, date.UTC().Format(time.RFC3339))
		}
	}
	c.mu.Lock()
	k, gen := c.keys, c.gen
	c.mu.Unlock()
	page, err := c.publicPage(ctx, k, "/2/tweets/search/recent", q, 15, 10, gen)
	if err != nil {
		return "", toolError(err, c)
	}
	return c.publicPageText(page), nil
}

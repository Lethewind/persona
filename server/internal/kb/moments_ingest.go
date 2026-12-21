package kb

import (
	"context"
	"errors"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// PutMomentBatch archives a connector feed under the caller's post write lock.
// Return the completed prefix on error so its index can still be refreshed.
func (st *Store) PutMomentBatch(ctx context.Context, p assistantwire.KBPosts) ([]string, error) {
	if len(p.Posts) > connectorwire.PostsPerPut {
		return nil, errors.New("too many posts in one call")
	}

	now := time.Now().UTC()
	out := make([]string, len(p.Posts))
	for i, in := range p.Posts {
		if ctx.Err() != nil {
			return out[:i], ctx.Err()
		}
		post := in.Post
		if strings.TrimSpace(post.ID) == "" || len(in.Comments) > connectorwire.PostCommentsMost {
			out[i] = connectorwire.PostRefused
			continue
		}
		old, ok := st.MomentPost(post.ID)
		if ok && old.Source != "" && old.Source != p.Connector {
			out[i] = connectorwire.PostRefused
			continue
		}
		m := &MomentPost{ID: post.ID, Author: post.Author, AuthorID: post.AuthorID, Anonymous: post.Anonymous, Categories: post.Categories,
			Text: textfmt.CutBytes(post.Text, connectorwire.PostTextMost), Images: post.Images, Reactions: post.Reactions, CommentCount: post.CommentCount,
			At: post.At.UTC(), SeenAt: now, CommentsOf: -1, Mine: post.Mine, Source: p.Connector, Feed: post.Feed}
		// It concerns the user when the connector archives it as a conversation too (one of its names, the post's id).
		m.Concerns = slices.ContainsFunc(p.Sources, func(src string) bool {
			_, ok := st.Chat(ChatID(src, post.ID))
			return ok
		})
		out[i] = connectorwire.PostNew
		if ok {
			m.CommentsOf, m.CommentsAt = old.CommentsOf, old.CommentsAt
			m.Concerns = m.Concerns || old.Concerns
			out[i] = connectorwire.PostSame
			if old.CommentCount != post.CommentCount {
				out[i] = connectorwire.PostChanged
			}
		}
		comments := []MomentComment(nil)
		switch {
		case in.Comments != nil:
			comments = momentComments(in.Comments)
			m.CommentsOf, m.CommentsAt = post.CommentCount, now
		case post.CommentCount == 0 && m.CommentsOf != 0: // nothing to read: settled at once
			comments = []MomentComment{}
			m.CommentsOf, m.CommentsAt = 0, now
		}
		if err := st.PutMomentPost(m, comments); err != nil {
			return out[:i], err
		}
	}
	return out, nil
}

// PutMomentComments replaces a connector post's comments under the same lock.
func (st *Store) PutMomentComments(p assistantwire.KBPosts) error {
	if len(p.Comments) > connectorwire.PostCommentsMost {
		return errors.New("too many comments")
	}
	post, ok := st.MomentPost(p.ID)
	if !ok || post.Source != "" && post.Source != p.Connector {
		return errors.New("no such post of this connector's in the archive")
	}
	post.Source, post.CommentCount, post.CommentsOf, post.CommentsAt = p.Connector, p.Count, p.Count, time.Now().UTC()
	return st.PutMomentPost(post, momentComments(p.Comments))
}

func momentComments(in []connectorwire.PostComment) []MomentComment {
	comments := make([]MomentComment, 0, len(in))
	for _, c := range in {
		comments = append(comments, MomentComment{Author: c.Author, ReplyTo: c.ReplyTo, Text: textfmt.CutBytes(c.Text, connectorwire.PostTextMost), At: c.At.UTC()})
	}
	return comments
}

// PendingMomentPosts lists retained posts with an outdated comment count for this connector.
func (st *Store) PendingMomentPosts(source string, limit int, cutoff time.Time) []connectorwire.PendingPost {
	if limit <= 0 || limit > connectorwire.PendingPostsMost {
		limit = connectorwire.PendingPostsMost
	}

	var todo []*MomentPost
	for _, post := range st.MomentPosts() {
		if (post.Source == "" || post.Source == source) && !post.At.Before(cutoff) && post.CommentCount > 0 && post.CommentsOf != post.CommentCount {
			todo = append(todo, post)
		}
	}
	sort.Slice(todo, func(i, j int) bool { return todo[i].At.After(todo[j].At) })
	out := []connectorwire.PendingPost{}
	for _, post := range todo {
		if len(out) >= limit {
			break
		}
		out = append(out, connectorwire.PendingPost{ID: post.ID, CommentCount: post.CommentCount, At: post.At})
	}
	return out
}

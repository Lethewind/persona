package sessioncache

const (
	// BacklogInitialTurns is the number of latest exchanges sent on initial WS subscribe backlog.
	BacklogInitialTurns = 2
	// BacklogMaxPages caps WS catch-up at 4,000 items (8 × 500) before signaling more_after.
	BacklogMaxPages = 8
)

// BacklogQuery constructs the cache Query matching one WebSocket backlog page.
func BacklogQuery(since, after int, lazy, fold bool) Query {
	if since > 0 {
		return Query{after: true, afterSeq: after, lazyImages: lazy}
	}
	return Query{turns: BacklogInitialTurns, foldWork: fold, lazyImages: lazy}
}

// BacklogParams builds the session.items RPC parameter map for one WebSocket backlog page.
func BacklogParams(sid string, since, after int, lazy, fold bool) map[string]any {
	params := map[string]any{"session_id": sid, "lazy_images": lazy}
	if since > 0 {
		params["after_seq"] = after
	} else {
		params["turns"] = BacklogInitialTurns
		if fold {
			params["fold_work"] = true
		}
	}
	return params
}

// BacklogNext computes whether a catch-up backlog loop should request another page,
// the next after_seq cursor, and whether maxPages capped the catch-up (more_after).
func BacklogNext(since, page, maxPages int, p Page) (nextAfter int, more bool, cappedMoreAfter bool) {
	items := p.Items()
	more = since > 0 && p.MoreAfter() && len(items) > 0
	if more && page+1 >= maxPages {
		return 0, false, true
	}
	if !more {
		return 0, false, false
	}
	nextAfter = items[len(items)-1].Seq
	if to := p.ToSeq(); to != nil && *to > nextAfter {
		nextAfter = *to
	}
	return nextAfter, true, false
}

// BacklogFetch executes one WebSocket backlog session.items call. For the
// initial latest-page backlog (page == 0 && since == 0), it fences the read
// with BeginRead, warms the cache with StoreRead on success, and falls back to
// StaleRead on NodeUnavailable failures so clients receive a stale snapshot
// instead of an error frame.
func (c *Cache) BacklogFetch(
	key Key,
	session Session,
	sid string,
	since, after, page int,
	lazy, fold bool,
	fetch func(params map[string]any, out *Page) error,
) (Page, error) {
	params := BacklogParams(sid, since, after, lazy, fold)
	q := BacklogQuery(since, after, lazy, fold)
	initial := page == 0 && since == 0
	var ticket Ticket
	if initial {
		ticket = c.BeginRead(key)
	}
	var res Page
	if err := fetch(params, &res); err != nil {
		if initial && NodeUnavailable(err) {
			if p, ok := c.StaleRead(key, session, q, ticket); ok {
				return p, nil
			}
		}
		return Page{}, err
	}
	if initial {
		c.StoreRead(key, ticket, session, q, res)
	}
	return res, nil
}

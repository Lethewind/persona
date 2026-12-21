package codexdaemon

// JoinQueue is the bounded background-join dispatcher book for one app-server
// instance (#13578). It owns the queued/joined id sets and the active-worker
// count; the node supplies the goroutines, the join RPC and the context.
//
// The book is not safe for concurrent use by itself: the node serialises its
// methods with the remote's join lock, exactly as it did before the move.
type JoinQueue struct {
	queue  []string
	queued map[string]bool
	active int
	limit  int
}

// NewJoinQueue returns a book allowing at least one concurrent worker; limit
// <= 0 falls back to 1.
func NewJoinQueue(limit int) *JoinQueue {
	if limit < 1 {
		limit = 1
	}
	return &JoinQueue{queued: map[string]bool{}, limit: limit}
}

// Enqueue adds the non-empty ids that are not already queued and returns how
// many new workers must be started to fill the concurrency limit.
func (q *JoinQueue) Enqueue(ids []string) (start int) {
	if q.queued == nil {
		q.queued = map[string]bool{}
	}
	for _, id := range ids {
		if id == "" || q.queued[id] {
			continue
		}
		q.queued[id] = true
		q.queue = append(q.queue, id)
	}
	for q.active < q.limit && len(q.queue) > 0 {
		q.active++
		start++
	}
	return start
}

// Pop takes the next queued id for a worker. It reports ok=false when the
// queue is empty; the caller must have incremented active via Enqueue.
func (q *JoinQueue) Pop() (id string, ok bool) {
	if len(q.queue) == 0 {
		return "", false
	}
	id = q.queue[0]
	q.queue = q.queue[1:]
	delete(q.queued, id)
	return id, true
}

// Finish decrements the active-worker count when a worker exits.
func (q *JoinQueue) Finish() {
	if q.active > 0 {
		q.active--
	}
}

// Active reports the current worker count.
func (q *JoinQueue) Active() int { return q.active }

// Pending reports how many ids are waiting in the queue.
func (q *JoinQueue) Pending() int { return len(q.queue) }

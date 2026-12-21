package node

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/usageledger"
	"github.com/nwverse/persona/server/internal/tokenuse"
	usagemeterlocal "github.com/nwverse/persona/server/internal/usagemeter/local"
)

// Database-backed opencode usage state machine lives in usageledger. The root
// keeps the *Node database-path/SQL environment adapter and the historical
// opencodeUsage name with *Node-shaped methods for white-box tests.

type usageQuery interface {
	agent() string
	poll(ctx context.Context, n *Node, cutoff time.Time) []tokenuse.Record
	between(ctx context.Context, n *Node, start, end time.Time) ([]tokenuse.Record, error)
	first(ctx context.Context, n *Node) time.Time
	dir(session string) string
}

type opencodeUsage struct {
	usageledger.OpencodeQuery
}

func (o *opencodeUsage) dir(session string) string { return o.Dir(session) }

func (o *opencodeUsage) agent() string { return o.Agent() }

type opencodeNodeEnv struct{ n *Node }

func (e opencodeNodeEnv) DBPath() string { return e.n.opencodeDB() }

func (e opencodeNodeEnv) SQL(ctx context.Context, query string, into any) error {
	return querySQLite(ctx, e.n.opencodeDB(), query, into)
}

func (e opencodeNodeEnv) FileStamp(path string) string { return fileStamp(path) }

func (e opencodeNodeEnv) Loggerf(format string, args ...any) {
	if e.n.logger != nil {
		e.n.logger.Printf(format, args...)
	}
}

func (o *opencodeUsage) poll(ctx context.Context, n *Node, cutoff time.Time) []tokenuse.Record {
	return o.OpencodeQuery.Poll(ctx, opencodeNodeEnv{n: n}, cutoff)
}

func (o *opencodeUsage) between(ctx context.Context, n *Node, start, end time.Time) ([]tokenuse.Record, error) {
	return o.OpencodeQuery.Between(ctx, opencodeNodeEnv{n: n}, start, end)
}

func (o *opencodeUsage) first(ctx context.Context, n *Node) time.Time {
	return o.OpencodeQuery.First(ctx, opencodeNodeEnv{n: n})
}

func (n *Node) usageQueries() []usageQuery { return []usageQuery{&opencodeUsage{}} }

// opencodeDB is opencode's database path; "" for a session-scoped node.
func (n *Node) opencodeDB() string {
	if n.sessionScope != nil {
		return ""
	}
	return usagemeterlocal.OpencodeDB(n.home)
}

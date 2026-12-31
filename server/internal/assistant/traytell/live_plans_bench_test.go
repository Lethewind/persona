package traytell

import (
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// livePlanList is a to-do list of 5000 rows in 40 conversations with the first live rows open, each naming a plan.
// mainOwned gives the main conversation three plans in four.
func livePlanList(live int, mainOwned bool) ([]assistantwire.TrayTodo, map[string]assistantwire.TrayPlan) {
	rows, plans := benchList(5000, 0)
	for i := range rows {
		row := &rows[i]
		id := string(row.PlanID)
		if i < live {
			row.DoneAt = time.Time{}
		}
		p := plans[id]
		switch i % 5 {
		case 0:
			p.State = "open"
		case 1:
			p.State = "dismissed"
		}
		if mainOwned && i%4 != 0 {
			p.Conversation, row.Origin = "chat_0", "chat_0"
		}
		plans[id] = p
	}
	return rows, plans
}

// BenchmarkRoundLivePlans: a live round after one session changed state, which sorts every conversation's tray again
// with the plans the open to-dos name.
func BenchmarkRoundLivePlans(b *testing.B) {
	for _, c := range []struct {
		live      int
		mainOwned bool
	}{{90, false}, {360, false}, {1440, false}, {1440, true}} {
		name := fmt.Sprintf("live=%d/spread", c.live)
		if c.mainOwned {
			name = fmt.Sprintf("live=%d/main_owned", c.live)
		}
		b.Run(name, func(b *testing.B) {
			rows, plans := livePlanList(c.live, c.mainOwned)
			sessions, interactions := hotPathTraySessions()
			in := hotPathTrayInput(interactions)
			load := func(ids []string) map[string]assistantwire.TrayPlan {
				out := make(map[string]assistantwire.TrayPlan, len(ids))
				for _, id := range ids {
					if p, ok := plans[id]; ok {
						out[id] = p
					}
				}
				return out
			}
			rowsFn := trayRowsSlice(rows)
			var teller Teller
			teller.Round(1, rowsFn, load, in, sessions, time.UTC)
			b.ReportAllocs()
			for i := 0; b.Loop(); i++ {
				state := "working"
				if i%2 == 0 {
					state = "idle"
				}
				sessions[0].State, sessions[0].Status = state, state
				teller.Round(1, rowsFn, load, in, sessions, time.UTC)
			}
		})
	}
}

package rulebooks

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
)

// candidate coalesces the latest lapse into one reminder per conversation.
// A newer compliant reply clears pending advice. Only a fresh lapse after the
// cooldown can qualify again, even if the manager has restarted.
func (l *auditLedger) candidate(t auditTarget, cfg auditConfig, now time.Time, active map[assistantwire.LedgerEntryID]string) (int, violationCount) {
	var best violationCount
	latest := -1
	for i := len(l.Samples) - 1; i >= 0; i-- {
		s := l.Samples[i]
		if s.Target != t || (s.Verdict == "uncertain" && s.Reminded == 0) {
			continue
		}
		if latest < 0 {
			if s.Reminded != 0 || len(s.Findings) == 0 || now.Unix()-s.At >= 86400 {
				return -1, best
			}
			latest = i
		}
		if s.Reminded != 0 {
			if l.Samples[latest].At < s.Reminded+int64(cfg.CooldownHours)*3600 {
				return -1, best
			}
			break
		}
	}
	if latest < 0 {
		return -1, best
	}
	for _, count := range l.Counts {
		if active != nil && active[count.RuleID] == "" {
			continue
		}
		if count.Target != t || count.Count < cfg.Threshold || count.Count <= best.Count {
			continue
		}
		for _, f := range l.Samples[latest].Findings {
			if f.RuleID == count.RuleID {
				best = count
			}
		}
	}
	if best.Count == 0 {
		return -1, best
	}
	return latest, best
}

// Correction is read only by the main or leader context builder. It uses a
// fast negative cache and checks current visibility before claiming once.
// Neither the reply nor the evaluator's free text goes into a conversation.
func (c *Component) Correction(ctx context.Context, machine, session string, now time.Time) string {
	a := c.advisor
	if a == nil || session == "" {
		return ""
	}
	l := a.snapshot.Load()
	if l == nil {
		if !c.host.StoreInstalled() {
			return ""
		}
		read, cancel := context.WithTimeout(ctx, time.Second)
		var loaded auditLedger
		_, err := c.host.Store().Setting(read, auditKey, &loaded)
		cancel()
		if err != nil {
			return ""
		}
		loaded.trim(now)
		l = a.publish(&loaded)
	}
	t := auditTarget{Machine: machine, Session: session}
	if session != c.host.MainConversation(ctx) {
		t.Direction = session
	}
	i, _ := l.candidate(t, a.cfg, now, nil)
	if i < 0 {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if current, ok := c.target(ctx, session); !ok || current != t {
		return ""
	}
	rules, err := c.auditRules(ctx, t, now, now, l.Samples[i].Findings)
	if err != nil || len(rules) == 0 {
		return ""
	}
	i, count := l.candidate(t, a.cfg, now, rules)
	if i < 0 {
		return ""
	}
	st, ok := c.host.Store().(auditStore)
	if !ok {
		return ""
	}
	claimed := false
	err = a.edit(ctx, st, now, func(current *auditLedger) bool {
		claimed = false
		j, next := current.candidate(t, a.cfg, now, rules)
		if j < 0 || next != count || current.Samples[j].Message != l.Samples[i].Message {
			return false
		}
		current.Samples[j].Reminded = now.Unix()
		claimed = true
		return true
	})
	if err != nil || !claimed {
		return ""
	}
	record, _ := json.Marshal(assistantwire.RuleAuditExample{RuleID: count.RuleID, Count: count.Count})
	return prompts.RenderRuleCorrection(string(record))
}

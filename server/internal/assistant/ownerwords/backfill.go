package ownerwords

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/ownerwords/source"
	"github.com/nwverse/persona/server/internal/assistant/ownerwords/utterance/utteranceadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/wireids"
)

// The queue's backfill (`personad assistant owner-utterances backfill`, docs/assistant/owner-utterances.md): the
// owner's lines of a fixed window, read from what the manager already stores, through the same rules and the same
// checks as the writers at arrival (words.go). It is also the queue's measurement: with --dry-run it opens the
// database read-only, writes nothing, and prints what it would keep, per channel, source and rule, and with --sample a
// spread of those lines for a hand check.
//
// What it reads: the chat search index's user lines (assistant_search_items, kept as the owner's by
// searchtext.IndexText when the index read them; their client message ids are not stored there, and conversation
// titles live on the computers, so neither is filled in) and the owner-input record (session_work_events of kind
// owner_input, kept 30 days; only the app's sends to an Agent, never the assistant's own conversations). Lines the
// index or the record never had (a conversation the index has not read yet, a send from before #22076) are not found.

// backfillMax is the most lines read from each store in one run: a window holding more says so.
const backfillMax = 200_000

// BackfillStore is what the backfill reads, and writes without --dry-run (Tables: whether it has the queue's table).
type BackfillStore interface {
	SearchUserItemsBetween(ctx context.Context, from, to time.Time, limit int) ([]db.SearchHitRow, error)
	ConversationOrigins(ctx context.Context) (map[string]db.ConversationOrigin, error)
	GuestConversations(ctx context.Context) (map[string]string, error)
	OwnerInputEventsBetween(ctx context.Context, kind string, from, to time.Time) ([]db.WorkEvent, error)
	PutOwnerUtterance(ctx context.Context, r db.OwnerUtteranceRow) (bool, error)
	Tables(ctx context.Context) ([]string, error)
}

var _ BackfillStore = (*db.DB)(nil)

// Open opens the manager's database for the backfill: read-only for a dry run (which needs no owner_utterances table
// yet), else for writing. Its close lets it go.
type Open func(ctx context.Context, dryRun bool) (st BackfillStore, close func(), err error)

// Command is `assistant owner-utterances backfill --since T --until T [--dry-run] [--sample N]` on the database open
// opens, `assistant owner-utterances triage --since T --until T --dry-run --model-file F …` (triage_command.go) on it
// read-only, and `assistant owner-utterances triage --since T --until T [--max-new N] [--rows]` and `assistant
// owner-utterances correct --line ID (--task TASK | --not-task)` (window_command.go) through the running manager, which
// hub reaches.
func Command(ctx context.Context, args []string, stdout, stderr io.Writer, open Open, hub Hub) error {
	if len(args) > 0 && args[0] == "triage" {
		return triageCommand(ctx, args[1:], stdout, stderr, open, hub)
	}
	if len(args) > 0 && args[0] == "correct" {
		return correctCommand(ctx, args[1:], stdout, stderr, hub)
	}
	if len(args) == 0 || args[0] != "backfill" {
		return errors.New("usage: assistant owner-utterances backfill --since RFC3339 --until RFC3339 [--dry-run] [--sample N] | " +
			"triage --since RFC3339 --until RFC3339 --dry-run --model-file FILE [--allow-other-model] [--lang L] [--rows] | " +
			"triage --since RFC3339 --until RFC3339 [--max-new N] [--rows] [--manager ID] | " +
			"correct --line ID (--task TASK | --not-task) [--manager ID]")
	}
	flags := flag.NewFlagSet("assistant owner-utterances backfill", flag.ContinueOnError)
	flags.SetOutput(stderr)
	sinceRaw := flags.String("since", "", "the window's start, RFC 3339 (inclusive)")
	untilRaw := flags.String("until", "", "the window's end, RFC 3339 (exclusive)")
	dryRun := flags.Bool("dry-run", false, "open the database read-only and only print what would be kept")
	sample := flags.Int("sample", 0, "also print this many of the lines kept, spread over the window, for a hand check")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("assistant owner-utterances backfill takes no arguments")
	}
	since, err := time.Parse(time.RFC3339, *sinceRaw)
	if err != nil {
		return fmt.Errorf("--since: %w", err)
	}
	until, err := time.Parse(time.RFC3339, *untilRaw)
	if err != nil {
		return fmt.Errorf("--until: %w", err)
	}
	if !since.Before(until) {
		return errors.New("--until must be after --since")
	}
	if *sample < 0 {
		return errors.New("--sample cannot be negative")
	}
	st, closeStore, err := open(ctx, *dryRun)
	if err != nil {
		return err
	}
	defer closeStore()
	if !*dryRun {
		tables, err := st.Tables(ctx)
		if err == nil && !slices.Contains(tables, "owner_utterances") {
			err = errors.New("it has no owner_utterances yet: run a build with the queue first")
		}
		if err != nil {
			return fmt.Errorf("the manager's database: %w", err)
		}
	}
	return Backfill(ctx, st, since.UTC(), until.UTC(), *dryRun, *sample, stdout)
}

// backfillKey groups the lines a backfill counts.
type backfillKey struct{ channel, source, rule string }

// backfillCount is what a backfill did with one group's lines: read, kept (the rules and the core took them), left out
// (the core refused them, or they could not be masked), the same place again within the run, and, writing, stored or
// already there.
type backfillCount struct{ read, kept, refused, again, stored, present int }

// window is what a backfill read of a window: the lines kept (each once, in the order read, with the group it counts
// in), the counts per group, and whether the chat search index had more lines than one run reads.
type window struct {
	kept      []keptLine
	counts    map[backfillKey]*backfillCount
	truncated bool
}

// keptLine is one line a backfill keeps, and its group.
type keptLine struct {
	key backfillKey
	row db.OwnerUtteranceRow
}

func (w *window) count(k backfillKey) *backfillCount {
	c := w.counts[k]
	if c == nil {
		c = &backfillCount{}
		w.counts[k] = c
	}
	return c
}

// The groups a backfill counts: the chat search index's lines and the owner-input record's.
var (
	chatKey  = backfillKey{string(modapi.OwnerUtteranceChannelPersona), string(modapi.OwnerUtteranceSourceOwnerApp), string(modapi.OwnerUtteranceRuleChatSearch)}
	inputKey = backfillKey{string(modapi.OwnerUtteranceChannelPersona), string(modapi.OwnerUtteranceSourceOwnerApp), string(modapi.OwnerUtteranceRuleOwnerInput)}
)

// backfillInheritedItems applies the live writer's ancestor rule to the window already read, without more database
// queries. The result is keyed by session, then by the item ids that session inherited rather than wrote itself.
func backfillInheritedItems(ctx context.Context, origins map[string]db.ConversationOrigin, lines []db.SearchHitRow) (map[string]map[string]bool, error) {
	indexed := map[conversationPlace]map[string][]string{}
	wanted := map[conversationPlace]map[string]string{}
	var sessions []conversationPlace
	for _, l := range lines {
		place := conversationPlace{machine: l.MachineID, session: l.SessionID}
		if indexed[place] == nil {
			indexed[place] = map[string][]string{}
			wanted[place] = map[string]string{}
			sessions = append(sessions, place)
		}
		indexed[place][l.ItemID] = append(indexed[place][l.ItemID], l.Body)
		wanted[place][l.ItemID] = l.Body
	}
	read := func(_ context.Context, machine, session string, _ []string) (map[string][]string, error) {
		return indexed[conversationPlace{machine: machine, session: session}], nil
	}
	out := map[string]map[string]bool{}
	for _, place := range sessions {
		present, err := inheritedSideItems(ctx, origins, place.machine, place.session, wanted[place], read)
		if err != nil {
			return nil, err
		}
		out[place.session] = present
	}
	return out, nil
}

// readWindow reads the window [since, until) from st and keeps the owner's lines as the writers at arrival would.
func readWindow(ctx context.Context, st BackfillStore, since, until time.Time) (window, error) {
	type candidate struct {
		key      backfillKey
		record   utteranceadapt.Record
		evidence modapi.OwnerUtteranceEvidence
	}
	w := window{counts: map[backfillKey]*backfillCount{}}
	var candidates []candidate
	lines, err := st.SearchUserItemsBetween(ctx, since, until, backfillMax)
	if err != nil {
		return w, fmt.Errorf("read the chat search index: %w", err)
	}
	w.truncated = len(lines) >= backfillMax
	origins, err := st.ConversationOrigins(ctx)
	if err != nil {
		return w, fmt.Errorf("read the conversations' origins: %w", err)
	}
	guests, err := st.GuestConversations(ctx)
	if err != nil {
		return w, fmt.Errorf("read the guest conversations: %w", err)
	}
	inherited, err := backfillInheritedItems(ctx, origins, lines)
	if err != nil {
		return w, fmt.Errorf("read the conversations' inherited items: %w", err)
	}
	for _, l := range lines {
		w.count(chatKey).read++
		text, ok := ownerWordsLine(l.Body)
		copied := inherited[l.SessionID][l.ItemID]
		// A conversation an extension opened, or a guest answering someone else, holds their words, not the owner's,
		// as the writer at arrival leaves it out. A side chat's inherited history is a copy too, not a new utterance.
		if !ok || l.TS.IsZero() || copied || conversationOfSomeoneElse(origins, guests, l.SessionID) {
			w.count(chatKey).refused++
			continue
		}
		candidates = append(candidates, candidate{key: chatKey, record: utteranceadapt.Record{
			At: l.TS, Channel: chatKey.channel, Source: chatKey.source, Machine: l.MachineID, Session: l.SessionID,
			Item: l.ItemID, Text: text,
		}, evidence: modapi.OwnerUtteranceEvidence{Rule: modapi.OwnerUtteranceRuleChatSearch, Backfill: true}})
	}
	events, err := st.OwnerInputEventsBetween(ctx, source.OwnerInputEvent, since, until)
	if err != nil {
		return w, fmt.Errorf("read the owner-input record: %w", err)
	}
	for _, e := range events {
		w.count(inputKey).read++
		text := source.OwnerInputText(e.Detail)
		if text == "" {
			w.count(inputKey).refused++
			continue
		}
		id := OwnerInputClientMsgID(e.Detail)
		candidates = append(candidates, candidate{key: inputKey, record: utteranceadapt.Record{
			At: e.At, Channel: inputKey.channel, Source: inputKey.source, Machine: e.MachineID, Session: e.SessionID,
			Item: agentSendItem(id, e.At), Text: text,
		}, evidence: modapi.OwnerUtteranceEvidence{Rule: modapi.OwnerUtteranceRuleOwnerInput, Route: assistantwire.OwnerInputApp,
			Principal: principalFullDevice, ClientMsgID: wireids.ClientMsgID(id), Backfill: true}})
	}
	seen := map[[3]string]bool{}
	for _, c := range candidates {
		row, err := arrival(c.record, c.evidence)
		if err != nil {
			w.count(c.key).refused++
			continue
		}
		place := [3]string{row.MachineID, row.SessionID, row.ItemID}
		if seen[place] {
			w.count(c.key).again++
			continue
		}
		seen[place] = true
		w.count(c.key).kept++
		w.kept = append(w.kept, keptLine{key: c.key, row: row})
	}
	return w, nil
}

// Backfill reads the window [since, until) from st, keeps the owner's lines as the writers at arrival
// would, writes them unless dryRun, and prints the counts and a sample of sample lines to out.
func Backfill(ctx context.Context, st BackfillStore, since, until time.Time, dryRun bool, sample int, out io.Writer) error {
	w, err := readWindow(ctx, st, since, until)
	if err != nil {
		return err
	}
	all, count := w.kept, w.count
	if !dryRun {
		all = all[:0]
		for _, k := range w.kept {
			c := count(k.key)
			stored, err := st.PutOwnerUtterance(ctx, k.row)
			switch {
			case errors.Is(err, db.ErrConversationDeleted):
				// Deletion won after the window was read. Omit the line
				// from the sample as well as the queue.
				c.kept--
				c.refused++
				continue
			case err != nil:
				return fmt.Errorf("store a line of %s: %w", k.row.MachineID, err)
			case stored:
				c.stored++
			default:
				c.present++
			}
			all = append(all, k)
		}
	}

	mode := "written"
	if dryRun {
		mode = "dry run: read-only, nothing written"
	}
	fmt.Fprintf(out, "owner utterances in [%s, %s) (%s)\n", since.Format(time.RFC3339), until.Format(time.RFC3339), mode)
	if w.truncated {
		fmt.Fprintf(out, "warning: the chat search index has more than %d lines in this window; only the first %d were read: narrow it\n",
			backfillMax, backfillMax)
	}
	keys := []backfillKey{chatKey, inputKey}
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "channel\tsource\trule\tread\tkept\tleft out\tsame place\tstored\talready there")
	var total backfillCount
	for _, k := range keys {
		c := count(k)
		total.read, total.kept, total.refused, total.again = total.read+c.read, total.kept+c.kept, total.refused+c.refused, total.again+c.again
		total.stored, total.present = total.stored+c.stored, total.present+c.present
		fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%d\t%d\t%d\t%s\t%s\n", k.channel, k.source, k.rule, c.read, c.kept, c.refused, c.again,
			backfillWritten(c.stored, dryRun), backfillWritten(c.present, dryRun))
	}
	fmt.Fprintf(tw, "total\t\t\t%d\t%d\t%d\t%d\t%s\t%s\n", total.read, total.kept, total.refused, total.again,
		backfillWritten(total.stored, dryRun), backfillWritten(total.present, dryRun))
	if err := tw.Flush(); err != nil {
		return err
	}
	if sample <= 0 || len(all) == 0 {
		return nil
	}
	// A spread over the window: the lines kept in time order, every len/n-th of them.
	slices.SortStableFunc(all, func(a, b keptLine) int {
		return cmp.Or(a.row.At.Compare(b.row.At), strings.Compare(a.row.ItemID, b.row.ItemID))
	})
	n := min(sample, len(all))
	fmt.Fprintf(out, "\nsample: %d of %d lines kept, spread over the window (text masked, cut to 160 characters)\n", n, len(all))
	for i := range n {
		k := all[i*len(all)/n]
		fmt.Fprintf(out, "%d. %s  %s  %s  %s/%s  item %s\n   %s\n", i+1, k.row.At.Format(time.RFC3339), k.key.rule, k.row.Source,
			k.row.MachineID, k.row.SessionID, k.row.ItemID, strings.Join(strings.Fields(textfmt.Clip(k.row.Text, 160)), " "))
	}
	return nil
}

// backfillWritten is a count of writes, "-" in a dry run.
func backfillWritten(n int, dryRun bool) string {
	if dryRun {
		return "-"
	}
	return fmt.Sprint(n)
}

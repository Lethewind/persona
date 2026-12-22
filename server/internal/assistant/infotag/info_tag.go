package infotag

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/infotagcap"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/turnread"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// Tagging information with categories (#13246, docs/assistant/health.md "Information categories"). Collecting is not
// limited: every assistant conversation is tagged, whatever track it runs in, so its information can follow its
// categories wherever it is used. A conversation's categories are its track's default categories (a floor nobody
// takes away) and what was tagged since: by the info.tag use after each turn, by an agent, or by the user, who alone
// takes one away. The categories only grow otherwise.

const (
	// TurnText bounds how much of a turn (what the user said, then the reply) is tagged.
	TurnText = 1000
	cacheMax = 4000
	// StoreTimeout bounds reading or writing one object's categories.
	StoreTimeout = 5 * time.Second
)

// Completed-turn tagging is asynchronous, so a slow model stream has time to finish without delaying the user.
var turnTimeout = time.Minute // a var so tests can compress the budget without sleeping (hooks.go)

// CategoryStore keeps the categories (assistant_info_categories).
type CategoryStore interface {
	AddInfoCategories(ctx context.Context, kind, ref string, cats []string, by, model string) error
	RemoveInfoCategories(ctx context.Context, kind, ref string, cats []string) error
	InfoCategories(ctx context.Context, kind string, refs []string) (map[string][]db.InfoCategory, error)
}

var _ CategoryStore = (*db.DB)(nil)

// Who tags a category (assistant_info_categories.by): the user is the only one who takes one away.
const (
	ByModel = "model"
	ByUser  = db.InfoCategoryByUser
)

// CategoryCapture is the info-category kind of a quick capture's tags; its ref is the capture id
// (assistant_captures). It is re-exported here so the capture component names the kind through this
// package without importing internal/db itself.
const CategoryCapture = db.InfoCategoryCapture

// NoneTagged is the category kept for a conversation tagged with none: it says the conversation was tagged, and is no
// category (normalization leaves it out).
const NoneTagged = ""

// normalize is cats as the manager keeps them: known ones only, each once, in order. ok is false when one was not a
// known category (it is left out).
func (c *Component) normalize(cats []string) (out []string, ok bool) {
	known, _ := c.host.Categories()
	return infotagcap.Normalize(cats, known)
}

// CategoryState is the information categories of conversation sid (a session id, on whichever computer it runs): its
// track's default categories and the ones tagged and not taken away by the user, and whether the conversation was
// ever tagged (the store keeps a row for it, NoneTagged for none found). ok is false when they could not all be told
// (its track or the store could not be read): a use outside its track takes it then for sensitive.
func (c *Component) CategoryState(ctx context.Context, sid string) (cats []string, tagged, ok bool) {
	space, known := c.host.ConversationSpace(ctx, sid)
	return c.CategoryStateIn(ctx, sid, space, known)
}

// CategoryStateIn is CategoryState of conversation sid of track space, known telling whether its track is.
func (c *Component) CategoryStateIn(ctx context.Context, sid, space string, known bool) (cats []string, tagged, ok bool) {
	floor, registered := c.host.TrackFloor(ctx, space)
	cats = append(cats, floor...)
	ok = known && registered
	if st, durable := c.host.Store().(CategoryStore); durable && sid != "" {
		rctx, cancel := context.WithTimeout(ctx, StoreTimeout)
		rows, err := st.InfoCategories(rctx, db.InfoCategoryConversation, []string{sid})
		cancel()
		if err != nil {
			c.host.Logf("info categories: read %s: %v", sid, err)
			ok = false
		}
		for _, r := range rows[sid] {
			tagged = true
			if !r.RemovedByUser {
				cats = append(cats, r.Category)
			}
		}
	}
	cats, _ = c.normalize(cats)
	return cats, tagged, ok
}

// tagConversation adds cats to conversation sid's categories, by a tagger (model names the model, when one did): a
// category the user took away is not added back unless by is the user. Unknown categories are left out.
func (c *Component) tagConversation(ctx context.Context, sid string, cats []string, by, model string) error {
	cats, _ = c.normalize(cats)
	st, durable := c.host.Store().(CategoryStore)
	if !durable || sid == "" || len(cats) == 0 {
		return nil
	}
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), StoreTimeout)
	defer cancel()
	return st.AddInfoCategories(wctx, db.InfoCategoryConversation, sid, cats, by, model)
}

// TurnStart starts tagging the turn of assistant conversation machine/sid that just ended, in the background and
// within the turn's budget, when the conversation waits for that (Host.Waiting); a send joins the run.
func (c *Component) TurnStart(ctx context.Context, machine, sid string) {
	c.host.Waiting().Start(ctx, sid, c.Latest(machine, sid, turnTimeout))
}

// TurnSettled tags the turn of assistant conversation machine/sid that just ended, unless a send or the run its end
// started (TurnStart) already tagged it (Latest, shared through infotagwait); a meeting's batch is no turn here (the
// root's turnEnded).
func (c *Component) TurnSettled(ctx context.Context, machine, sid string) {
	c.host.Waiting().Resolve(ctx, sid, turnTimeout+StoreTimeout, c.Latest(machine, sid, turnTimeout))
}

// Latest tags the latest turn of assistant conversation machine/sid within timeout: what the user said and the reply,
// its first TurnText characters. It reports whether nothing is left to tag; a turn that cannot be read or tagged, or a
// newer one at work, leaves the conversation's categories as they were and the conversation waiting. It asks no model
// when the answer cannot change anything (covers): the turn is settled with the categories the conversation carries,
// its track's defaults kept as its own (keepFloor).
func (c *Component) Latest(machine, sid string, timeout time.Duration) func(context.Context) bool {
	return func(ctx context.Context) bool {
		if _, durable := c.host.Store().(CategoryStore); !durable {
			return true
		}
		sess, ok := c.host.DecoratedSession(machine, sid)
		if !ok {
			sess, ok = c.host.Session(ctx, machine, sid)
		}
		if !ok || !sess.Assistant || sess.Starting {
			return !(ok && sess.Assistant) // a conversation still starting is tagged at its turn's end
		}
		if sess.Status == proto.StatusWorking {
			return false // a newer turn: tagged when it ends
		}
		if rows, err := c.rows(ctx, sid); err == nil {
			if floor, ok := c.covers(ctx, sid, rows); ok {
				if err := c.keepFloor(ctx, sid, floor, rows); err != nil {
					c.host.Logf("info categories: tag %s: %v", sid, err)
					return false
				}
				return true
			}
		}
		ask, answer, turnItems, err := turnread.Last(ctx, c.host, machine, sid)
		if err != nil {
			return false
		}
		text := infotagcap.TurnText(ask, answer, TurnText)
		if text == "" {
			return true
		}
		// Native transcript close only: a pre-read session status must not invent a turn identity.
		turnID, _ := transcript.LastTurnEnd(turnItems)
		focus := c.Focus(ctx, spaceOf(sess))
		fp, fpErr := c.host.Models().ModelFingerprint(ctx, models.PurposeInfoTag)
		answers := c.host.Answers()
		capKey := ""
		if fpErr == nil {
			_, version := c.host.Categories()
			capKey = infotagcap.Key(version, fp, strings.Join(focus, ","), text)
			if cached, ok := answers.Get(capKey); ok {
				answers.RecordSuccess(sid)
				if err := c.keepTurnTags(ctx, sid, cached); err != nil {
					c.host.Logf("info categories: tag %s: %v", sid, err)
					return false
				}
				return true // consume a successful local answer even if this sid was capped
			}
			now := time.Now()
			allowed := false
			if timeout < turnTimeout {
				allowed = answers.BeforeShort(sid, fp, capKey, now)
			} else {
				allowed = answers.Before(sid, fp, capKey, now)
			}
			if !allowed {
				if turnID == "" {
					return false // no native closing identity: never turn a suppressed probe into a known floor
				}
				fails := answers.Failures(sid)
				c.host.Logf("info tag %s: failure cap after %d attempts; using the deterministic track floor", sid, fails)
				return true // settle the waiter; CategoryStateIn merges the floor without a fake model-none row
			}
		}
		var cats []string
		if fpErr != nil {
			err = fpErr // one fingerprint snapshot; never do a second, differently-attributed model call
		} else {
			cats, err = c.tagResolved(ctx, text, focus, timeout, fp, capKey)
		}
		if err != nil && !ai.IsNotConfigured(err) {
			// A proven terminal model-unavailable answer is in the shared (provider, model) cooldown: the call was
			// not sent. Do not burn this conversation's failure streak on a global model condition (that would cap
			// every sid independently and delay recovery); leave the turn waiting so the settle path retries once
			// the cooldown's half-open probe clears. The resolve gate itself makes this a cheap local skip.
			if models.IsTerminalModelCooldown(err) {
				c.host.Logf("info tag %s: model cooldown skip: %v", sid, Failure(err))
				return false
			}
			shortDeadline := errors.Is(err, context.DeadlineExceeded) && timeout < turnTimeout
			if fpErr == nil && !shortDeadline {
				record := answers.RecordFailure
				if timeout < turnTimeout {
					record = answers.RecordShortFailure
				}
				if record(sid, fp, capKey, turnID, time.Now()) {
					c.host.Logf("info tag %s: consecutive failure cap reached across turns", sid)
					return true // the cap-reaching failure itself settles the waiter with the track floor
				}
			}
			c.host.Logf("info tag %s: %v", sid, Failure(err))
			return false
		}
		if err == nil {
			if fpErr == nil {
				answers.RecordSuccess(sid)
			}
			if err := c.keepTurnTags(ctx, sid, cats); err != nil {
				c.host.Logf("info categories: tag %s: %v", sid, err)
				return false
			}
		}
		return true
	}
}

// rows are conversation sid's category rows, removed ones included.
func (c *Component) rows(ctx context.Context, sid string) ([]db.InfoCategory, error) {
	st, _ := c.host.Store().(CategoryStore)
	rctx, cancel := context.WithTimeout(ctx, StoreTimeout)
	defer cancel()
	rows, err := st.InfoCategories(rctx, db.InfoCategoryConversation, []string{sid})
	return rows[sid], err
}

// covers reports whether a tagging of conversation sid, of rows, could add nothing: every category the manager knows
// is its track's default (floor), already tagged, or taken away by the user, which no tagger but the user adds back.
// A conversation whose track cannot be told, a track the registry does not know, or an empty catalogue covers nothing.
func (c *Component) covers(ctx context.Context, sid string, rows []db.InfoCategory) (floor []string, covered bool) {
	space, placed := c.host.ConversationSpace(ctx, sid)
	floor, registered := c.host.TrackFloor(ctx, space)
	if !placed || !registered || sid == "" {
		return nil, false
	}
	have := slices.Clone(floor)
	for _, r := range rows {
		have = append(have, r.Category)
	}
	known, _ := c.host.Categories()
	if len(known) == 0 {
		return nil, false
	}
	for _, cat := range known {
		if !slices.Contains(have, cat) {
			return nil, false
		}
	}
	return floor, true
}

// keepFloor keeps the track's default categories (floor) a covered conversation sid carries as its own rows, the ones
// it does not have yet: what tagging could have found stays then if the track's defaults shrink or the conversation
// moves to another track. With none to add, a conversation never tagged gets the marker that it was (NoneTagged).
func (c *Component) keepFloor(ctx context.Context, sid string, floor []string, rows []db.InfoCategory) error {
	var add []string
	for _, cat := range floor {
		if !slices.ContainsFunc(rows, func(r db.InfoCategory) bool { return r.Category == cat }) {
			add = append(add, cat)
		}
	}
	if len(add) == 0 && len(rows) > 0 {
		return nil
	}
	return c.keepTurnTags(ctx, sid, add)
}

// keepTurnTags keeps what the model tagged of a turn of conversation sid: its categories, or that it was tagged with
// none (NoneTagged).
func (c *Component) keepTurnTags(ctx context.Context, sid string, cats []string) error {
	cats, _ = c.normalize(cats)
	if len(cats) > 0 {
		return c.tagConversation(ctx, sid, cats, ByModel, "")
	}
	st, durable := c.host.Store().(CategoryStore)
	if !durable {
		return nil
	}
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), StoreTimeout)
	defer cancel()
	return st.AddInfoCategories(wctx, db.InfoCategoryConversation, sid, []string{NoneTagged}, ByModel, "")
}

// Focus are the categories a track's tagging looks for especially (InfoTag.Focus): its effective tag_focus (#13472)
// and its default categories, which everything from it carries anyway (the health space's focus stays health). None
// for the main space or a track the registry does not know.
func (c *Component) Focus(ctx context.Context, space string) []string {
	defaults, tagFocus, ok := c.host.TrackFocus(ctx, space)
	if !ok {
		return nil
	}
	focus, _ := c.normalize(append(slices.Clone(defaults), tagFocus...))
	return focus
}

// Failure says why tagging failed, never the text: unconfigured, paused, timeout or the error.
func Failure(err error) string {
	switch {
	case ai.IsNotConfigured(err):
		return "no model set up"
	case errors.Is(err, context.DeadlineExceeded):
		return "timed out"
	}
	var paused *ai.PausedError
	if errors.As(err, &paused) {
		return "model paused"
	}
	return err.Error()
}

// Tag tags text with the information categories it carries, by the info.tag use; timeout bounds the model's call
// alone, not reading which model it is. Answers are kept by the text, the focus and the model, so the same text is
// tagged once.
func (c *Component) Tag(ctx context.Context, text string, focus []string, timeout time.Duration) ([]string, error) {
	return c.tagResolved(ctx, text, focus, timeout, "", "")
}

func (c *Component) tagResolved(ctx context.Context, text string, focus []string, timeout time.Duration, fp, key string) ([]string, error) {
	focus, _ = c.normalize(focus)
	known, version := c.host.Categories()
	var err error
	if fp == "" {
		fp, err = c.host.Models().ModelFingerprint(ctx, models.PurposeInfoTag)
		if err != nil {
			return nil, err
		}
	}
	if key == "" {
		key = infotagcap.Key(version, fp, strings.Join(focus, ","), text)
	}
	answers := c.host.Answers()
	if cats, ok := answers.Get(key); ok {
		return cats, nil
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	// An answer naming a category the manager does not know keeps the known ones.
	cats, err := infotagcap.TagInfoWith(cctx, c.host.Models().PurposeModel(models.PurposeInfoTag), text, focus, known)
	cancel()
	if err != nil {
		return nil, err
	}
	answers.Put(key, cats, cacheMax)
	return cats, nil
}

// ExitTag classifies text leaving conversation sid of space within budget when enabled.
// It reports the resolved categories, whether the space is registered (known), whether a main-space CLI launcher
// skipped tagging, and any synchronous tagging failure. Never expose the model error to callers of a tool.
func (c *Component) ExitTag(ctx context.Context, text, sid, space string, budget time.Duration, enabled bool) (cats []string, known, cliSkipped bool, tagErr error) {
	floor, known := c.host.TrackFloor(ctx, space)
	text = strings.TrimSpace(text)
	if !known || len(floor) > 0 || text == "" || !enabled {
		return floor, known, false, nil
	}
	b, err := c.host.Models().ResolveModel(ctx, models.PurposeInfoTag)
	if err != nil {
		return floor, true, false, nil
	}
	cfg, err := c.host.Models().ApiConfig(ctx, b)
	if err != nil || !cfg.Configured() {
		return floor, true, false, nil
	}
	if space == "" && cfg.RunLauncher != "" {
		return floor, true, true, nil
	}
	clipped := text
	if r := []rune(text); len(r) > TurnText {
		clipped = string(r[:TurnText])
	}
	got, err := c.Tag(ctx, clipped, c.Focus(ctx, space), budget)
	if err == nil || ai.IsNotConfigured(err) {
		out, _ := c.normalize(append(got, floor...))
		return out, true, false, nil
	}
	c.host.Logf("info tag: a text leaving %q: %v", sid, Failure(err))
	return floor, true, false, err
}

// KBWriteTag classifies text for a kb_update/kb_relations write in conversation sid of space:
//   - synchronous tagging completion or unneeded call keeps known unchanged;
//   - main-space CLI launcher skip falls back to the conversation's known CategoryState (allowing normal text when no
//     sensitive category is attached, preserving known sensitive categories, and failing closed on store read errors);
//   - real tagging timeout or model failure returns known=false so EvaluateKBWrite fails closed.
func (c *Component) KBWriteTag(ctx context.Context, text, sid, space string, budget time.Duration, enabled bool) (cats []string, known bool, tagErr error) {
	cats, known, cliSkipped, tagErr := c.ExitTag(ctx, text, sid, space, budget, enabled)
	if tagErr != nil {
		return cats, false, tagErr
	}
	if !cliSkipped || sid == "" {
		return cats, known, nil
	}
	stateCats, _, ok := c.CategoryStateIn(ctx, sid, space, known)
	if !ok {
		return cats, false, nil
	}
	out, _ := c.normalize(append(stateCats, cats...))
	return out, true, nil
}

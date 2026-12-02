package assistant

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// An agent's question goes to the assistant before the user (manager.json agents.delegate, off by default;
// docs/assistant/assistant.md "Assistant answers questions first"): the card shows on the apps at once, marked delegating, but nothing is pushed.
// The assistant answers what is the agent's own call (a technical option, a default, whether to run again, which
// branch) the way interaction_answer does, with why (delegate.go decides); it leaves red lines (irreversible, or seen
// by other people) and the goal itself to the user, with the context it filled in. When it does not decide in time,
// the user is asked as before: a question never waits on it. Permissions, plans, terminal dialogs and forms are never
// delegated.

// delegable: ix is a question the assistant decides on first. When it is, ix is noted as being answered by the
// assistant at once (claimDelegate), so the same question of the same agent coming while it decides goes to the user;
// forget takes the note back when no answer goes. forget is nil when ix is not delegable.
func (s *Service) delegable(ix proto.Interaction) (forget func()) {
	if orcaOwnerItemCard(ix) || delegateBlockedInteraction(ix) || !asksForInput(ix) {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	hello := s.hello(ctx)
	if !hello.Agents.Delegate.On() {
		return nil
	}
	if s.ownerKeepsAgentCard(ctx, ix) {
		return nil // the owner answers their Agents' questions themselves (ask_owner.go, #20354)
	}
	if ownerAuthLinkQuestion(ix) {
		return nil // external login / OAuth / SSO authorization links go straight to the owner
	}
	c, hasSession := s.session(ctx, ix.MachineID, ix.SessionID)
	var sessionPtr *proto.Session
	if hasSession {
		sessionPtr = &c
	}
	if s.delegatePolicyBlocked(ctx, ix, sessionPtr) {
		return nil
	}
	if (ix.ToolName == "ask_user" || hasSession && c.Assistant) && !delegateRulesConfigured(hello) {
		return nil
	}
	forget, ok := s.claimDelegate(ctx, ix)
	if !ok {
		s.workEvent(ix.MachineID, ix.SessionID, "delegate_repeat", map[string]any{"questions": len(ix.Questions)})
		return nil
	}
	return forget
}

// asksForInput: ix really asks something. An agent's own question (AskUserQuestion, a Codex request) waits for input
// by itself. A card the manager made from a stopped turn's text (workCardTool) asks only when one of its questions
// does: it has a question mark, or options of its own to pick from. A turn that ended on a statement ("waiting for the
// runner and the release") gets the card with only "OK, do as you said" / "Not now" on it: answering that for the user only
// sends the agent its own statement back, and it says the same again.
func asksForInput(ix proto.Interaction) bool {
	if ix.ToolName != workCardTool {
		return true
	}
	for _, q := range ix.Questions {
		if strings.ContainsAny(q.Question, "?？") {
			return true
		}
		own := 0
		for _, o := range q.Options {
			if _, canned := answerKeys[canonicalAnswer(o.Label)]; !canned {
				own++
			}
		}
		if own >= 2 {
			return true
		}
	}
	return false
}

// delegatedAsk is a question the assistant answered (or is deciding on) for the user: its text as delegateText has it,
// when, and the interaction it was (empty for one read back from the events).
type delegatedAsk struct {
	text string
	at   time.Time
	id   string
}

// delegateRepeatFor is how long an answer the assistant gave keeps it from answering the same question of the same
// agent again.
const delegateRepeatFor = 24 * time.Hour

// delegateText is what ix asks, for telling the same question again apart: its questions' words, without spaces,
// punctuation or case.
func delegateText(ix proto.Interaction) string {
	var b strings.Builder
	for _, q := range ix.Questions {
		for _, r := range strings.ToLower(q.Question) {
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				b.WriteRune(r)
			}
		}
	}
	return b.String()
}

// sameAsk: a and b (delegateText's) ask the same thing, word for word or nearly (an agent saying its line again
// rewords a little: "wait for the runner + release", "wait for the runner and release").
func sameAsk(a, b string) bool {
	if a == b {
		return true
	}
	pairs := func(s string) map[[2]rune]int {
		r := []rune(s)
		out := map[[2]rune]int{}
		for i := 0; i+1 < len(r); i++ {
			out[[2]rune{r[i], r[i+1]}]++
		}
		return out
	}
	pa, pb := pairs(a), pairs(b)
	na, nb, both := 0, 0, 0
	for k, n := range pa {
		na += n
		both += min(n, pb[k])
	}
	for _, n := range pb {
		nb += n
	}
	return na+nb > 0 && float64(2*both)/float64(na+nb) >= 0.8
}

// claimDelegate: unless the assistant answered (or is deciding on) the same question of ix's agent within
// delegateRepeatFor, notes ix as the assistant's, in the same lock as the check, so two of the same question never both
// go to it. It does not answer one again: the agent asking once more means the answer did not settle it, and the user
// should see it. forget takes the note back.
func (s *Service) claimDelegate(ctx context.Context, ix proto.Interaction) (forget func(), ok bool) {
	s.loadDelegated(ctx)
	text := delegateText(ix)
	if text == "" {
		return func() {}, true
	}
	k := [2]string{ix.MachineID, ix.SessionID}
	d := delegatedAsk{text: text, at: time.Now(), id: ix.ID}
	cutoff := d.at.Add(-delegateRepeatFor)
	s.work.mu.Lock()
	defer s.work.mu.Unlock()
	for _, o := range s.work.delegated[k] {
		if o.at.After(cutoff) && sameAsk(o.text, text) {
			return nil, false
		}
	}
	s.addDelegatedLocked(k, d)
	return func() {
		s.work.mu.Lock()
		defer s.work.mu.Unlock()
		list := s.work.delegated[k]
		for i, o := range list {
			if o == d {
				s.work.delegated[k] = append(list[:i:i], list[i+1:]...)
				return
			}
		}
	}, true
}

// rememberDelegated keeps the answer the assistant gave for ix (claimDelegate's) in the events, so a restart keeps it.
func (s *Service) rememberDelegated(ix proto.Interaction) {
	if text := delegateText(ix); text != "" {
		s.workEvent(ix.MachineID, ix.SessionID, "delegated", map[string]any{"text": text})
	}
}

func (s *Service) addDelegated(k [2]string, d delegatedAsk) {
	s.work.mu.Lock()
	defer s.work.mu.Unlock()
	s.addDelegatedLocked(k, d)
}

// addDelegatedLocked is addDelegated with s.work.mu held.
func (s *Service) addDelegatedLocked(k [2]string, d delegatedAsk) {
	cutoff := time.Now().Add(-delegateRepeatFor)
	if s.work.delegated == nil {
		s.work.delegated = map[[2]string][]delegatedAsk{}
	}
	kept := []delegatedAsk{d}
	for _, o := range s.work.delegated[k] {
		if o.at.After(cutoff) {
			kept = append(kept, o)
		}
	}
	s.work.delegated[k] = kept
}

// loadDelegated reads the answers the assistant gave within delegateRepeatFor back from the events, once.
func (s *Service) loadDelegated(ctx context.Context) {
	s.work.mu.Lock()
	loaded := s.work.delegatedLoaded
	s.work.mu.Unlock()
	st := s.workDB()
	if loaded || st == nil {
		return
	}
	events, err := st.WorkEvents(ctx, time.Now().Add(-delegateRepeatFor))
	if err != nil {
		s.logf("delegate: read back the answers given: %v", err)
		return // tried again next time
	}
	s.work.mu.Lock()
	if s.work.delegatedLoaded {
		s.work.mu.Unlock()
		return
	}
	s.work.delegatedLoaded = true
	s.work.mu.Unlock()
	for _, e := range events {
		if text, _ := e.Detail["text"].(string); e.Kind == "delegated" && text != "" {
			s.addDelegated([2]string{e.MachineID, e.SessionID}, delegatedAsk{text: text, at: e.At})
		}
	}
}

// delegate shows ix as delegating and has the assistant decide on it, in the background; forget is delegable's. That
// the assistant decides on it is kept (delegate_start), so a manager restarting meanwhile goes on with it
// (resumeDelegations).
func (s *Service) delegate(ix proto.Interaction, forget func()) {
	s.delegateMark(ix, "delegate_start")
	s.delegateSince(ix, forget, time.Now())
}

// delegateSince is delegate for a decision that started at since: now, or before the manager restarted.
func (s *Service) delegateSince(ix proto.Interaction, forget func(), since time.Time) {
	s.fleet.mu.Lock()
	if p := s.fleet.interactions[ix.ID]; p != nil {
		p.ix.Delegating = true
	}
	s.fleet.mu.Unlock()
	shown := ix
	shown.Delegating = true
	s.show(shown)
	go s.delegateNow(ix, forget, since)
}

// delegateNow waits for the assistant's call on ix (until agents.delegate's timeout after since at most), then answers
// it or tells the user. A call that comes too late is dropped. forget takes back delegable's note unless the answer
// went.
func (s *Service) delegateNow(ix proto.Interaction, forget func(), since time.Time) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	timeout := s.hello(ctx).Agents.Delegate.Timeout()
	cancel()
	ctx, cancel = context.WithDeadline(context.Background(), since.Add(timeout))
	defer cancel()
	type decided struct {
		res DelegateResult
		err error
	}
	got := make(chan decided, 1)
	go func() {
		res, err := s.delegateCall(ctx, DelegateParams{Interaction: s.withTask(ix)})
		got <- decided{res, err}
	}()
	var d decided
	select {
	case d = <-got:
	case <-ctx.Done():
		d.err = ctx.Err()
	}
	switch {
	case d.err != nil:
		s.logf("delegate %s: %v; asking the user", ix.ID, d.err)
	case d.res.Answer:
		// Noted since delegable: the agent has the answer at once and may ask the same again before this goes on.
		ok, err := s.answerQuestion(ix.MachineID, ix.SessionID, ix.ID, d.res.Answers, d.res.Reason)
		if ok {
			s.rememberDelegated(ix)
		} else if err == nil {
			forget() // no longer pending: no answer from the assistant
		}
		if ok || err == nil || errors.Is(err, errCodexAnswerQueued) {
			s.delegateMark(ix, "delegate_end")
			return // answered, or no longer pending (the user answered it meanwhile)
		}
		s.logf("delegate %s: answer: %v; asking the user", ix.ID, err)
	default:
		ix.Delegate = d.res.Ask
	}
	s.delegateMark(ix, "delegate_end") // before the user is told: a restart after this does not tell them twice
	forget()                           // a repeat may arrive as soon as the first card becomes the user's
	s.escalate(ix)
}

// ---- a manager restart while the assistant decides (#2587) ----

// delegateMark keeps in session_work_events that the assistant started (delegate_start) or stopped (delegate_end)
// deciding on ix: the pending card it is about comes back after a restart without its delegating mark, and the
// decision going on in the background does not come back at all.
func (s *Service) delegateMark(ix proto.Interaction, kind string) {
	s.workEvent(ix.MachineID, ix.SessionID, kind, map[string]any{"id": ix.ID})
}

// openDelegations are the cards the assistant had started deciding on and not stopped (delegateMark), by id, with when
// it started, as the events of the last delegateRepeatFor have them.
func (s *Service) openDelegations(ctx context.Context) map[string]time.Time {
	st := s.workDB()
	if st == nil {
		return nil
	}
	events, err := st.WorkEvents(ctx, time.Now().Add(-delegateRepeatFor))
	if err != nil {
		s.logf("delegate: read back the questions being decided: %v", err)
		return nil
	}
	open := map[string]time.Time{}
	for _, e := range events { // oldest first: the latest mark of a card decides
		id, _ := e.Detail["id"].(string)
		switch {
		case id == "":
		case e.Kind == "delegate_start":
			open[id] = e.At
		case e.Kind == "delegate_end":
			delete(open, id)
		}
	}
	return open
}

// resumeDelegations goes on, after a restart, with the restored cards (pending here, not on their way to a supervisor:
// restoreRoute) that the last manager had left with the assistant (openDelegations). Within agents.delegate's timeout
// of when it started, the assistant decides on one again for the time left; past it (delegate_failed, reason
// restart), or when the assistant may not take it now (delegating turned off, the same question answered before), the
// user is told of it as escalate tells them. The other restored cards were the user's before the restart and were told
// then: they are not told again. It reports whether it took any of the cards on.
func (s *Service) resumeDelegations(ctx context.Context, restored ...proto.Interaction) bool {
	if len(restored) == 0 {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, historyTimeout) // the hub, or the hook, waits for it
	defer cancel()
	open := s.openDelegations(ctx)
	if len(open) == 0 {
		return false
	}
	timeout := s.hello(ctx).Agents.Delegate.Timeout()
	took := false
	for _, ix := range restored {
		since, ok := open[ix.ID]
		if !ok {
			continue
		}
		s.fleet.mu.Lock()
		p := s.fleet.interactions[ix.ID]
		still := p != nil && !p.claimed && !p.told && !p.ix.Delegating && p.ix.CreatedAt.Equal(ix.CreatedAt)
		s.fleet.mu.Unlock()
		if !still {
			s.delegateMark(ix, "delegate_end") // answered, told or routed meanwhile: the assistant is not on it
			continue
		}
		took = true
		if time.Since(since) < timeout {
			if forget := s.delegable(ix); forget != nil {
				s.delegateSince(ix, forget, since)
				continue
			}
		} else {
			s.workEvent(ix.MachineID, ix.SessionID, "delegate_failed", map[string]any{"id": ix.ID, "reason": "restart"})
		}
		s.delegateMark(ix, "delegate_end") // before the user is told, as delegateNow
		go s.escalate(ix)
	}
	return took
}

// delegateCall is Delegate, or what a test has in its place.
func (s *Service) delegateCall(ctx context.Context, p DelegateParams) (DelegateResult, error) {
	if f := s.delegateHook; f != nil {
		return f(ctx, p)
	}
	return s.Delegate(ctx, p)
}

// escalate tells the user of ix, still pending, with the assistant's context when it gave some.
func (s *Service) escalate(ix proto.Interaction) {
	s.fleet.mu.Lock()
	p := s.fleet.interactions[ix.ID]
	still := p != nil && !p.claimed && !p.told // told: a supervisor escalated it meanwhile (ask_route.go)
	if still {
		p.ix.Delegating, p.ix.Delegate = false, ix.Delegate
	}
	s.fleet.mu.Unlock()
	if still {
		s.tell(ix)
	}
}

// ---- "Change answer": the user changes an answer the assistant gave ----

// interactionRecorder is the store's one interaction with its outcome (db.DB).
type interactionRecorder interface {
	InteractionRecord(ctx context.Context, id string) (*db.InteractionRecord, error)
}

var (
	errNotDelegated = errors.New("only a question the assistant answered can be answered again")
	errNoAnswers    = errors.New("answers is required: an object of question → answer")
)

// serveReanswer is POST /api/v1/interactions/{id}/reanswer {answers}: a question the assistant answered for the user
// gets the user's answer instead. The agent went on with the first one already, so the new one goes to it as a
// message; the user's answer is kept as the task's (its record, its decisions).
func (s *Service) serveReanswer(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Answers map[string]string `json:"answers"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&body); err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	status, err := s.reanswerFor(r.Context(), r.PathValue("id"), body.Answers, r.Header.Get(RoleHeader) == roleExtension)
	var refused *ownerOnlyReanswer
	if errors.As(err, &refused) {
		s.refuseOwnerOnly(w, r, refused.ix, refused.card, "reanswer")
		return
	}
	if err != nil {
		apierr.Write(w, status, err)
		return
	}
	apierr.WriteJSON(w, map[string]any{"ok": true})
}

// reanswer sends the user's answers to a question the assistant answered (id) to its agent, once; the HTTP status
// goes with an error.
func (s *Service) reanswer(ctx context.Context, id string, answers map[string]string) (int, error) {
	return s.reanswerFor(ctx, id, answers, false)
}

func (s *Service) reanswerFor(ctx context.Context, id string, answers map[string]string, ext bool) (int, error) {
	st, ok := s.store().(interactionRecorder)
	if !ok {
		return http.StatusServiceUnavailable, errors.New("no interaction history")
	}
	rec, err := st.InteractionRecord(ctx, id)
	if err != nil {
		return http.StatusInternalServerError, err
	}
	if rec == nil || (ext && s.extensionHidesInteraction(ctx, *rec)) ||
		rec.Status != "resolved" || rec.Resolution == nil || rec.Resolution.AnsweredBy != proto.AnsweredByAssistant {
		return http.StatusConflict, errNotDelegated
	}
	ix := rec.Interaction
	// A changed answer is the owner's word to the agent: an extension may not give it for a card the owner alone
	// decides (owner_only_cards.go); it has no decline to fall back to.
	if card := ownerOnlyCardOf(ix); ext && card.ownerOnly() {
		return http.StatusForbidden, &ownerOnlyReanswer{ix: ix, card: card}
	}
	var items []prompts.AgentReanswerItem
	kept := map[string]string{}
	for _, q := range ix.Questions {
		a := strings.TrimSpace(answers[q.Question])
		if a == "" {
			continue
		}
		kept[q.Question] = a
		items = append(items, prompts.AgentReanswerItem{Question: q.Question, Before: rec.Resolution.Answers[q.Question], Answer: a})
	}
	if len(items) == 0 {
		return http.StatusBadRequest, errNoAnswers
	}
	text := prompts.RenderAgentReanswer(prompts.AgentReanswer{Language: answerLanguage(s.hello(ctx).Locale), Items: items})
	// Delivery language is not the identity of the user's answer. Keep the legacy
	// key so a locale change or upgrade cannot redeliver an already-sent override.
	sum := sha256.Sum256([]byte(prompts.RenderAgentReanswer(prompts.AgentReanswer{Items: items})))
	key := id + "_" + hex.EncodeToString(sum[:6])
	s.fleet.mu.Lock()
	sent := s.fleet.reanswered[key]
	s.fleet.mu.Unlock()
	if sent {
		return 0, nil // the same answer again: it went already
	}
	parts := make([]string, 0, len(items))
	for _, it := range items {
		parts = append(parts, it.Answer)
	}
	if handedOff, broken := s.handoffBrokenModelAnswer(ctx, ix, strings.Join(parts, "; ")); broken {
		if !handedOff {
			return http.StatusConflict, errModelRouteUnavailable
		}
		if err := s.deferWorkCard(ctx, ix, workT(s.lang(ctx), "you_skipped")); err != nil {
			return http.StatusInternalServerError, err
		}
	} else if err := s.sendToSession(ctx, ix.MachineID, ix.SessionID, text); err != nil {
		return http.StatusBadGateway, err
	}
	s.fleet.mu.Lock()
	if s.fleet.reanswered == nil {
		s.fleet.reanswered = map[string]bool{}
	}
	s.fleet.reanswered[key] = true
	s.fleet.mu.Unlock()
	res := proto.Resolution{Answers: kept}
	s.broadcastEvent(ctx, assistantwire.InteractionReansweredEvent{ID: wireids.InteractionID(id), Resolution: res, Type: assistantwire.InteractionReanswered})
	s.interactionResolvedSoon(context.WithoutCancel(ctx), InteractionResolved{Interaction: ix, Resolution: res, Status: "resolved"})
	return 0, nil
}

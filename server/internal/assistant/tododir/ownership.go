package tododir

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// TodoRef is the read-only ownership snapshot of a to-do passed into direction and transfer rules.
type TodoRef struct {
	governed                                                   bool
	id, title, origin, directionID, conversationID, supervisor string
	hasSupervision, closed                                     bool
}

// NewTodoRef constructs a TodoRef snapshot for direction ownership and transfer evaluation.
func NewTodoRef(id, title, origin, directionID, conversationID, supervisor string, hasSupervision, closed bool) TodoRef {
	return TodoRef{
		id: id, title: title, origin: origin, directionID: directionID,
		conversationID: conversationID, supervisor: supervisor,
		hasSupervision: hasSupervision, closed: closed,
	}
}

// MovePlan is a validated hand-over of a to-do's supervision to target; the zero value moves nothing.
// requireSupervisor is the conversation that must still supervise it when the move lands ("" for main).
type MovePlan struct {
	target, requireSupervisor string
}

// Target returns the target supervisor conversation ID, or "" when no supervision move is needed.
func (m MovePlan) Target() string { return m.target }

// RequireSupervisor returns the supervisor required to still hold the task at transfer time, or "" for main.
func (m MovePlan) RequireSupervisor() string { return m.requireSupervisor }

// MatchesSupervisorDirection reports whether an open to-do belongs to direction self: the supervisor its ledger
// names decides first; without one, a direction_id that names a current direction (leaders) or closedDir decides;
// and only a to-do with neither falls back to the conversation that opened it.
func MatchesSupervisorDirection(supervisor, directionID, origin, self, closedDir string, leaders []string) bool {
	if supervisor != "" {
		return supervisor == self
	}
	if directionID != "" && (slices.Contains(leaders, directionID) || directionID == closedDir) {
		return directionID == self || (closedDir != "" && directionID == closedDir)
	}
	return origin == self
}

// CheckDirectionLabel refuses a direction_id written on a to-do unless it is empty or names a current direction.
func CheckDirectionLabel(dir string, isLeader func(string) bool) error {
	if dir == "" || isLeader(dir) {
		return nil
	}
	return fmt.Errorf("direction_id %q is not a current direction: give a current direction's id, or \"\" for none", dir)
}

// ConversationPhrase names conversation id by its role in the workspace, for refusals and receipts read by a model.
func ConversationPhrase(id string, isMain, isLeader, isLeaderRef bool) string {
	switch {
	case isMain:
		return fmt.Sprintf("the main conversation (%s)", id)
	case isLeader:
		return "the direction lead " + id
	case isLeaderRef:
		return "task leader " + id
	default:
		return "conversation " + id
	}
}

// CapitalizeFirst upper-cases the leading ASCII letter of s for a phrase that opens a sentence.
func CapitalizeFirst(s string) string {
	if s != "" && s[0] >= 'a' && s[0] <= 'z' {
		return string(s[0]-'a'+'A') + s[1:]
	}
	return s
}

// HolderPhrase names who holds a to-do under the pull and claim precedence: supervisor, else current direction,
// else opening conversation, else the owner.
func HolderPhrase(supervisor, directionID, origin string, isLeader func(string) bool, describe func(string) string) string {
	switch {
	case supervisor != "":
		return CapitalizeFirst(describe(supervisor))
	case directionID != "" && isLeader(directionID):
		return "The direction lead " + directionID
	case origin != "":
		return CapitalizeFirst(describe(origin))
	default:
		return "The owner"
	}
}

// OpenerPhrase names who an unsupervised to-do with no current direction falls to.
func OpenerPhrase(origin string, describe func(string) string) string {
	if origin == "" {
		return "the owner"
	}
	return describe(origin)
}

// TaskTodoRefusal explains why a conversation cannot reuse todo_id and points it to transfer_supervision instead
// of opening a duplicate to-do.
func TaskTodoRefusal(id, holderPhrase string) error {
	return fmt.Errorf("todo_id %s cannot be used: it was not opened from this conversation, nor is it supervised by it. "+
		"%s holds it. Ask the main conversation to hand it over (todo_update with direction_id and transfer_supervision); "+
		"do not open another to-do for the same work", id, holderPhrase)
}

// CompleteCrossSession reports whether caller session self is completing a to-do owned or supervised by another
// conversation (or by an unknown caller when the to-do has an owner or supervisor).
func CompleteCrossSession(supervisor, origin, self string) bool {
	if sup := strings.TrimSpace(supervisor); sup != "" {
		return self == "" || self != sup
	}
	if orig := strings.TrimSpace(origin); orig != "" {
		return self == "" || self != orig
	}
	return false
}

// TransferRefused explains why a direction lead may not move a to-do supervised by cur.
func TransferRefused(title, id, cur string, isMain, isLeader func(string) bool, describe func(string) string) error {
	who := "only the main conversation or the owner can move it"
	if !isMain(cur) && isLeader(cur) {
		who = "only that supervisor, the main conversation, or the owner can move it"
	}
	return fmt.Errorf("to-do %q (%s) is supervised by %s: %s", title, id, describe(cur), who)
}

// WithinScope records the caller's checked authority without relaxing the concurrent transfer guard.
func (t TodoRef) WithinScope(allowed bool) TodoRef { t.governed = allowed; return t }

// PlanSupervisionMove validates todo_update's transfer_supervision before anything is written or asked.
func PlanSupervisionMove(
	self, mainID string,
	t TodoRef,
	label *string,
	isMain, isLeader func(string) bool,
	describe func(string) string,
	checkTarget func(string) error, intent ...string,
) (MovePlan, error) {
	main := mainID != "" && mainID == self
	if !main && !isLeader(self) {
		return MovePlan{}, errors.New("only the main conversation or a supervisor transfers supervision: nothing changed")
	}
	target := t.directionID
	if label != nil {
		target = *label
	} else if target == "" {
		return MovePlan{}, fmt.Errorf("to-do %q (%s) is filed under no direction: say who takes it with direction_id "+
			"(a current direction's id, or \"\" for the main conversation)", t.title, t.id)
	}
	if target == "" {
		target = mainID
	}
	if t.closed || !t.hasSupervision {
		return MovePlan{}, nil
	}
	cur := cmp.Or(t.supervisor, t.origin)
	same := cur == target && t.origin != ""
	if same && (len(intent) == 0 || intent[0] == "") {
		return MovePlan{}, nil
	}
	if t.origin == "" && t.supervisor == "" {
		return MovePlan{}, fmt.Errorf("to-do %q (%s) is the owner's own: it stays theirs", t.title, t.id)
	}
	if !main && cur != self && !t.governed {
		return MovePlan{}, TransferRefused(t.title, t.id, cur, isMain, isLeader, describe)
	}
	if target == "" {
		return MovePlan{}, errors.New("there is no main conversation to hand the to-do back to")
	}
	if err := checkTarget(target); err != nil {
		return MovePlan{}, fmt.Errorf("%s cannot take over to-do %q (%s): %w", target, t.title, t.id, err)
	}
	move := MovePlan{target: target}
	// A repair must not take the task back from a concurrent winner, even for main.
	if !main || same {
		move.requireSupervisor = cur
	}
	return move, nil
}

// StillSupervisedSuffix builds the trailing sentence naming who still supervises a to-do when a transfer did not run.
func StillSupervisedSuffix(who string, describe func(string) string) string {
	if who == "" {
		return ""
	}
	return " " + CapitalizeFirst(describe(who)) + " still supervises it."
}

// OwnershipNotes builds the follow-up receipt lines after a todo_update that touched direction_id, conversation_id,
// or transfer_supervision, so the caller sees which facts moved and which did not.
func OwnershipNotes(
	t TodoRef,
	noLedgerAsked, notMoved bool,
	isLeader, isOutside func(string) bool,
	describe func(string) string,
) []string {
	if t.closed {
		return nil
	}
	var notes []string
	dir := t.directionID
	current := dir != "" && isLeader(dir)
	sup := t.supervisor
	switch {
	case sup != "" && current && sup != dir && !notMoved:
		if isOutside(dir) {
			notes = append(notes, fmt.Sprintf("Still supervised by %s. Direction %s is an outside direction: it has no "+
				"conversation and cannot supervise, so the supervisor stays.", describe(sup), dir))
			break
		}
		notes = append(notes, fmt.Sprintf("Still supervised by %s. Direction %s will not pull it and cannot take it. "+
			"To hand it to %s call again with transfer_supervision=true.", describe(sup), dir, dir))
	case sup == "" && current && noLedgerAsked:
		notes = append(notes, fmt.Sprintf("This to-do has no supervision ledger, so there was none to transfer. "+
			"It belongs to direction %s by its label: %s pulls it and can take it.", dir, dir))
	case sup == "" && !current:
		notes = append(notes, fmt.Sprintf("This to-do has no supervision ledger. It now belongs to %s by the conversation that opened it.",
			OpenerPhrase(t.origin, describe)))
	}
	if current && t.conversationID != "" && t.conversationID != dir {
		notes = append(notes, fmt.Sprintf("Still tied to conversation %s's room. %s cannot list it with conversation_id=\"self\". "+
			"To untie, pass conversation_id=\"\".", t.conversationID, dir))
	}
	return notes
}

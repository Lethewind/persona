package collection

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/steam/internal/market"
	"github.com/nwverse/persona-extensions/extensions/steam/internal/workspace"
)

type Scenario string
type State string
type Kind string

const (
	MaxItems      = 256
	MaxOperations = 12
	MaxMembers    = 4

	Coop    Scenario = "coop"
	Solo    Scenario = "solo"
	Deck    Scenario = "deck"
	Sale    Scenario = "sale"
	Backlog Scenario = "backlog"
	Custom  Scenario = "custom"

	Candidate   State = "candidate"
	Shortlisted State = "shortlisted"
	Played      State = "played"
	Rejected    State = "rejected"

	Create            Kind = "create"
	Rename            Kind = "rename"
	SetTeam           Kind = "set_team"
	Archive           Kind = "archive"
	Unarchive         Kind = "unarchive"
	Add               Kind = "add"
	Move              Kind = "move"
	SetReason         Kind = "set_reason"
	Reject            Kind = "reject"
	Restore           Kind = "restore"
	UpdatePreferences Kind = "update_preferences"
	SetBudget         Kind = "set_budget"
)

var ErrConfirmation = errors.New("explicit user confirmation required")

type Authority struct {
	User      bool
	Confirmed bool
}

type Budget struct {
	Currency string `json:"currency"`
	Units    uint32 `json:"units"`
}

type Collection struct {
	ID          workspace.ObjectID    `json:"id"`
	Name        string                `json:"name"`
	Scenario    Scenario              `json:"scenario"`
	Players     int                   `json:"players"`
	Members     []string              `json:"members,omitempty"`
	Archived    bool                  `json:"archived,omitempty"`
	Preferences CollectionPreferences `json:"preferences"`
	Budget      Budget                `json:"budget,omitzero"`
	Items       []CandidateItem       `json:"items,omitempty"`
	Revision    workspace.Revision    `json:"-"`
	CreatedAt   time.Time             `json:"created_at"`
	UpdatedAt   time.Time             `json:"updated_at"`
}

type CandidateItem struct {
	AppID           uint32    `json:"appid"`
	State           State     `json:"state"`
	Reason          string    `json:"reason,omitempty"`
	RejectionReason string    `json:"rejection_reason,omitempty"`
	Locked          bool      `json:"locked,omitempty"`
	UserNote        string    `json:"user_note,omitempty"`
	UpdatedAt       time.Time `json:"updated_at"`
}

type Operation struct {
	Kind     Kind       `json:"op"`
	Name     string     `json:"name,omitempty"`
	Scenario Scenario   `json:"scenario,omitempty"`
	Players  int        `json:"players,omitempty"`
	Members  []string   `json:"members,omitempty"`
	AppID    uint32     `json:"appid,omitempty"`
	State    State      `json:"state,omitempty"`
	Reason   string     `json:"reason,omitempty"`
	Change   RuleChange `json:"change,omitzero"`
	Budget   Budget     `json:"budget,omitzero"`
}

type PersonalEdit struct {
	AppID  uint32  `json:"appid"`
	Note   *string `json:"note,omitempty"`
	Locked *bool   `json:"locked,omitempty"`
}

func Annotate(current Collection, edit PersonalEdit, at time.Time) (Collection, workspace.ChangeSummary, error) {
	index := slices.IndexFunc(current.Items, func(item CandidateItem) bool { return item.AppID == edit.AppID })
	if index < 0 || current.Archived || edit.Note == nil && edit.Locked == nil || at.IsZero() {
		return current, workspace.ChangeSummary{}, errors.New("invalid personal edit")
	}
	next := current
	next.Items = slices.Clone(current.Items)
	item := &next.Items[index]
	if edit.Note != nil {
		if *edit.Note != "" && !validText(*edit.Note, 2000) {
			return current, workspace.ChangeSummary{}, errors.New("invalid note")
		}
		item.UserNote = *edit.Note
	}
	if edit.Locked != nil {
		item.Locked = *edit.Locked
	}
	next.UpdatedAt, item.UpdatedAt = at, at
	next.Revision++
	return next, workspace.ChangeSummary{Revision: next.Revision, ChangedIDs: []workspace.ObjectID{current.ID}, Summary: "Update personal annotation"}, nil
}

func validText(value string, limit int) bool {
	return strings.TrimSpace(value) != "" && utf8.ValidString(value) && utf8.RuneCountInString(value) <= limit
}

func (list Collection) Item(appID uint32) (CandidateItem, bool) {
	for _, item := range list.Items {
		if item.AppID == appID {
			return item, true
		}
	}
	return CandidateItem{}, false
}

func Apply(current Collection, ops []Operation, actor Authority, at time.Time) (Collection, workspace.ChangeSummary, error) {
	if !current.ID.Valid() || len(ops) == 0 || len(ops) > MaxOperations || at.IsZero() {
		return current, workspace.ChangeSummary{}, errors.New("invalid collection edit")
	}
	next := current
	next.Items = slices.Clone(current.Items)
	var descriptions []string
	for _, op := range ops {
		description, err := next.apply(op, actor, at)
		if err != nil {
			return current, workspace.ChangeSummary{}, err
		}
		descriptions = append(descriptions, description)
	}
	next.Revision++
	next.UpdatedAt = at
	summary := workspace.ChangeSummary{Revision: next.Revision, ChangedIDs: []workspace.ObjectID{current.ID}, Summary: strings.Join(descriptions, "; ")}
	if len(summary.Summary) > 1024 {
		return current, workspace.ChangeSummary{}, errors.New("split this change into smaller requests")
	}
	return next, summary, nil
}

func (list *Collection) apply(op Operation, actor Authority, at time.Time) (string, error) {
	if list.Archived && op.Kind != Unarchive {
		return "", errors.New("collection is archived")
	}
	if (list.Name == "") != (op.Kind == Create) {
		return "", errors.New("collection must be created once")
	}
	switch op.Kind {
	case Create, Rename, SetTeam, Archive, Unarchive, SetBudget:
		if !actor.User {
			return "", ErrConfirmation
		}
	case UpdatePreferences:
		prefs, description, err := Preferences(list.Preferences).change(op.Change, actor)
		list.Preferences = CollectionPreferences(prefs)
		return description, err
	default:
		return list.editItem(op, actor, at)
	}
	switch op.Kind {
	case SetBudget:
		if list.Scenario != Sale || op.Budget.Units == 0 || !market.ValidCurrency(op.Budget.Currency) {
			return "", errors.New("expected a purchase collection and positive budget")
		}
		list.Budget = op.Budget
		return "Set purchase budget", nil
	case Archive, Unarchive:
		list.Archived = op.Kind == Archive
		if list.Archived {
			return "Archive collection", nil
		}
		return "Reopen collection", nil
	case Create, Rename:
		if !validText(op.Name, 100) {
			return "", errors.New("invalid collection name")
		}
		list.Name = strings.TrimSpace(op.Name)
		if op.Kind == Rename {
			return "Rename collection", nil
		}
		switch op.Scenario {
		case Coop, Solo, Deck, Sale, Backlog, Custom:
			list.Scenario, list.CreatedAt = op.Scenario, at
		default:
			return "", errors.New("invalid scenario")
		}
	}
	if op.Players < 1 || len(op.Members) > MaxMembers || len(op.Members) >= op.Players || len(op.Members) > 0 && list.Scenario != Coop {
		return "", errors.New("invalid team size")
	}
	for index, member := range op.Members {
		if !validText(member, 128) || slices.Contains(op.Members[:index], member) {
			return "", errors.New("invalid team member")
		}
	}
	list.Players, list.Members = op.Players, slices.Clone(op.Members)
	if op.Kind == Create {
		return "Create collection", nil
	}
	return "Update team", nil
}

func (list *Collection) editItem(op Operation, actor Authority, at time.Time) (string, error) {
	if op.AppID == 0 || op.Reason != "" && !validText(op.Reason, 400) {
		return "", errors.New("invalid candidate")
	}
	index := slices.IndexFunc(list.Items, func(item CandidateItem) bool { return item.AppID == op.AppID })
	if op.Kind == Add {
		if index >= 0 || len(list.Items) >= MaxItems {
			return "", errors.New("duplicate candidate or collection full")
		}
		list.Items = append(list.Items, CandidateItem{AppID: op.AppID, State: Candidate, Reason: op.Reason, UpdatedAt: at})
		return fmt.Sprintf("Add candidate %d", op.AppID), nil
	}
	if index < 0 {
		return "", errors.New("candidate not found")
	}
	item := &list.Items[index]
	if item.Locked && !actor.User {
		return "", ErrConfirmation
	}
	if item.State == Rejected && op.Kind != Restore {
		return "", errors.New("restore the excluded candidate first")
	}
	item.UpdatedAt = at
	switch op.Kind {
	case SetReason:
		item.Reason = op.Reason
		return fmt.Sprintf("Update reason for %d", op.AppID), nil
	case Move:
		if op.State != Candidate && op.State != Shortlisted && op.State != Played || item.State == op.State {
			return "", errors.New("invalid candidate transition")
		}
		if !actor.User && (item.State == Played || op.State == Played) {
			return "", ErrConfirmation
		}
		item.State = op.State
	case Reject:
		if op.Reason == "" || item.State == Played && !actor.User {
			return "", errors.New("rejection requires a reason and an active candidate")
		}
		item.State, item.RejectionReason = Rejected, op.Reason
	case Restore:
		if !actor.User || !actor.Confirmed || item.State != Rejected {
			return "", ErrConfirmation
		}
		item.State, item.RejectionReason = Candidate, ""
	default:
		return "", errors.New("unknown collection operation")
	}
	return fmt.Sprintf("Mark %d as %s", op.AppID, item.State), nil
}

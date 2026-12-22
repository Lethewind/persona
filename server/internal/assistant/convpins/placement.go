package convpins

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

var (
	ErrPlacementInvalid = i18n.Err("assistant-conversations.placement_invalid")
	ErrPlacementRole    = i18n.Err("assistant-conversations.placement_role")
	ErrPlacementOrigin  = i18n.Err("assistant-conversations.placement_origin")
)

// IsLarkOriginatedConversation reports whether an assistant conversation originated from Lark/Feishu
// (either a Lark /agent start or a non-main larkx/feishu channel conversation).
func IsLarkOriginatedConversation(origin, originRef string) bool {
	return origin == "lark_agent" || (origin == "channel" && (originRef == "larkx" || originRef == channel.Feishu))
}

func NormalizePlacements(items []assistantwire.ConversationPlacement, main, background string, valid func(string) bool) []assistantwire.ConversationPlacement {
	if len(items) == 0 {
		return nil
	}
	excluded := map[string]bool{main: true, background: true}
	var out []assistantwire.ConversationPlacement
	for _, it := range items {
		id := strings.TrimSpace(string(it.ConversationID))
		machine := strings.TrimSpace(string(it.MachineID))
		if excluded[id] || !valid(id) || machine == "" {
			continue
		}
		excluded[id] = true
		out = append(out, assistantwire.ConversationPlacement{
			ConversationID: wireids.ConversationID(id),
			MachineID:      wireids.MachineID(machine),
		})
	}
	return out
}

func DropPlacement(items *[]assistantwire.ConversationPlacement, id string) bool {
	prev := *items
	match := func(it assistantwire.ConversationPlacement) bool { return string(it.ConversationID) == id }
	if !slices.ContainsFunc(prev, match) {
		return false
	}
	*items = slices.DeleteFunc(slices.Clone(prev), match)
	return true
}

func ApplyPlacementViews(
	views map[string]*assistantwire.SessionView,
	view func(string, string) *assistantwire.SessionView,
	items []assistantwire.ConversationPlacement,
	main, background string,
	leaders []string,
	valid func(string) bool,
) {
	for _, placed := range NormalizePlacements(items, main, background, valid) {
		id := string(placed.ConversationID)
		if id == main || (background != "" && id == background) || slices.Contains(leaders, id) {
			continue
		}
		if cur := views[id]; cur != nil {
			if cur.Origin != "aside" {
				cur.ListedInAgents = true
			}
			continue
		}
		view(id, string(placed.MachineID)).ListedInAgents = true
	}
}

// ResolveConversation locates and verifies an eligible assistant conversation across assistant machines.
func ResolveConversation(
	id, primary, owner, manager string,
	loaded, outside bool,
	outsideErr, ineligibleErr error,
	machines []string,
	readLogical func() ([]db.LogicalConversation, error),
	sameMachine func(string, string) bool,
	lookup func(string) (proto.Session, bool),
	canonical func(string) string,
	inspect func(machine string, row proto.Session) (origin, ref, space string, guest, meeting, ok bool),
) (machine, origin, ref string, err error) {
	if !loaded {
		return "", "", "", ErrUnavailable
	}
	if outside {
		return "", "", "", outsideErr
	}
	logical, err := readLogical()
	if err != nil {
		return "", "", "", ErrUnavailable
	}
	row, err := Target(id, primary, owner, machines, logical, sameMachine, lookup)
	if err != nil {
		return "", "", "", err
	}
	machine = canonical(row.MachineID)
	origin, ref, space, guest, meeting, ok := inspect(machine, row)
	if !ok {
		return "", "", "", ErrUnavailable
	}
	if guest || meeting || space != "" || !Eligible(row, manager, origin, ref) {
		return "", "", "", ineligibleErr
	}
	return machine, origin, ref, nil
}

// ClassifyAssistant applies the manager's Assistant classification to a raw device session row.
func ClassifyAssistant(session proto.Session, present bool, isAssistant func() bool) (proto.Session, bool) {
	if !present {
		return proto.Session{}, false
	}
	session.Assistant = isAssistant() || session.LogicalPlaceholder && session.Assistant
	return session, session.Assistant
}

// EffectiveOrigin returns the recorded conversation origin/ref when present, else falls back to row fields.
func EffectiveOrigin(row proto.Session, origin, ref string, recorded bool) (string, string) {
	if !recorded {
		return row.Origin, row.OriginRef
	}
	return origin, ref
}

// CheckHandoffSource validates the direction handoff source state.
func CheckHandoffSource(isDirection, loaded, outside, ended, found, busy bool) error {
	if !isDirection {
		return ErrHandoffNotFound
	}
	if !loaded {
		return ErrUnavailable
	}
	if outside || ended {
		return ErrHandoffNotFound
	}
	if found && busy {
		return ErrHandoffBusy
	}
	return nil
}

// CheckHandoffTargetID validates the direction handoff target id against reserved roles.
func CheckHandoffTargetID(oldID, targetID, main, background string, reservedRole bool) error {
	if targetID == "" || targetID == oldID || targetID == main || targetID == background || reservedRole {
		return ErrRole
	}
	return nil
}

// HandoffTurns maps indexed conversation turns into prompt handoff turns.
func HandoffTurns(n int, get func(int) (role, text string)) []prompts.HandoffTurn {
	out := make([]prompts.HandoffTurn, n)
	for i := range n {
		role, text := get(i)
		out[i] = prompts.HandoffTurn{Role: role, Text: text}
	}
	return out
}

// RegisterAll registers both conversation pin routes and conversation placement routes.
func RegisterAll(
	handle func(string, http.HandlerFunc),
	manager string,
	valid func(string) bool,
	editPin func(context.Context, Command) (assistantwire.ConversationPinReceipt, error),
	editPlacement func(context.Context, string, bool) (assistantwire.ConversationPlacementReceipt, error),
) {
	Register(handle, manager, valid, editPin)
	RegisterPlacement(handle, manager, valid, editPlacement)
}

// FinishPlacement runs post-commit snapshot and session notifications after a placement update.
func FinishPlacement(changed bool, touched string, publish func(), notify func(string)) {
	if !changed {
		return
	}
	publish()
	if touched != "" {
		notify(touched)
	}
}

// ApplyPlacement moves an eligible Lark-originated conversation to Agents or back to Persona chats.
func ApplyPlacement(
	ctx context.Context,
	write settings.ProfileEdit,
	placements *[]assistantwire.ConversationPlacement,
	pins *[]assistantwire.ConversationPin,
	leaders []string,
	main, background, id string,
	listed, internal bool,
	sameMachine func(string, string) bool,
	resolve func(string) (machine, origin, ref string, err error),
) (assistantwire.ConversationPlacementReceipt, string, error) {
	receipt := assistantwire.ConversationPlacementReceipt{
		ConversationID: wireids.ConversationID(id),
		Placement:      assistantwire.ConversationPlacementChats,
		ListedInAgents: listed,
	}
	if listed {
		receipt.Placement = assistantwire.ConversationPlacementAgents
	}
	if internal {
		receipt.Changed = DropPlacement(placements, id)
		return receipt, "", nil
	}
	facts, err := readEvidence(ctx, write.ReadGuarded, sameMachine)
	if err != nil {
		return receipt, "", err
	}
	if !listed {
		for _, row := range facts.deleted {
			if !row.Hidden && row.ID == id {
				return receipt, "", ErrDeleted
			}
		}
		var touched string
		for _, existing := range *placements {
			if string(existing.ConversationID) == id {
				touched = string(existing.MachineID)
				break
			}
		}
		receipt.Changed = DropPlacement(placements, id)
		return receipt, touched, nil
	}
	if id == main || (background != "" && id == background) || slices.Contains(leaders, id) {
		return receipt, "", ErrPlacementRole
	}
	if facts.archives[id] != nil {
		return receipt, "", ErrArchived
	}
	machine, origin, ref, err := resolve(id)
	if err != nil {
		return receipt, "", err
	}
	if err := facts.check(machine, id); err != nil {
		return receipt, "", err
	}
	if !IsLarkOriginatedConversation(origin, ref) {
		return receipt, "", ErrPlacementOrigin
	}
	entry := assistantwire.ConversationPlacement{
		ConversationID: wireids.ConversationID(id),
		MachineID:      wireids.MachineID(machine),
	}
	idx := slices.IndexFunc(*placements, func(it assistantwire.ConversationPlacement) bool {
		return string(it.ConversationID) == id
	})
	changed := false
	if idx < 0 {
		*placements = append(slices.Clone(*placements), entry)
		changed = true
	} else if !sameMachine(string((*placements)[idx].MachineID), machine) {
		next := slices.Clone(*placements)
		next[idx] = entry
		*placements = next
		changed = true
	}
	if DropPin(pins, id) {
		changed = true
	}
	receipt.Changed = changed
	return receipt, machine, nil
}

func RegisterPlacement(
	handle func(string, http.HandlerFunc),
	manager string,
	valid func(string) bool,
	edit func(context.Context, string, bool) (assistantwire.ConversationPlacementReceipt, error),
) {
	handle(assistantwire.RouteConversationPlacement, func(writer http.ResponseWriter, req *http.Request) {
		if !requestrole.Full(req) || req.Header.Get(assistantwire.ExtensionHeader) != "" {
			apierr.Write(writer, http.StatusForbidden, requestrole.ErrAnswerOnly)
			return
		}
		id := strings.TrimSpace(req.PathValue("id"))
		if !valid(id) {
			apierr.Write(writer, http.StatusBadRequest, i18n.Err("assistant-conversation_delete.invalid"))
			return
		}
		if target := assistantwire.NamedManager(req); target != "" && target != manager || req.URL.Query().Get("space") != "" {
			apierr.Write(writer, http.StatusNotFound, ErrMissing)
			return
		}
		var in assistantwire.ConversationPlacementRequest
		dec := json.NewDecoder(io.LimitReader(req.Body, 4096))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&in); err != nil {
			apierr.Write(writer, http.StatusBadRequest, ErrPlacementInvalid)
			return
		}
		var trailing any
		if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
			apierr.Write(writer, http.StatusBadRequest, ErrPlacementInvalid)
			return
		}
		placement := assistantwire.ConversationPlacementTarget(strings.TrimSpace(string(in.Placement)))
		var listed bool
		switch placement {
		case assistantwire.ConversationPlacementAgents:
			listed = true
		case "", assistantwire.ConversationPlacementChats:
			placement = assistantwire.ConversationPlacementChats
			listed = false
		default:
			apierr.Write(writer, http.StatusBadRequest, ErrPlacementInvalid)
			return
		}
		receipt, err := edit(req.Context(), id, listed)
		if err != nil {
			writePlacementError(writer, err)
			return
		}
		receipt.Placement = placement
		apierr.WriteJSON(writer, receipt)
	})
}

func writePlacementError(writer http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrPlacementRole):
		apierr.WriteCode(writer, http.StatusConflict, "conversation_role_conflict", err)
	case errors.Is(err, ErrPlacementOrigin):
		apierr.WriteCode(writer, http.StatusConflict, "conversation_origin_ineligible", err)
	default:
		writeError(writer, err)
	}
}

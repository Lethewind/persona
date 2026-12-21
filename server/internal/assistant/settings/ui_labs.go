package settings

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

type uiLabField struct {
	id    string
	field func(*assistantwire.UILabs) *assistantwire.LabChoice
}

var mainContextMenu = &uiLabField{"main_context_menu", func(v *assistantwire.UILabs) *assistantwire.LabChoice { return &v.MainContextMenu }}

var uiLabFields = []*uiLabField{
	{"health_main_chat", func(v *assistantwire.UILabs) *assistantwire.LabChoice { return &v.HealthMainChat }},
	{"todo_detail_layout", func(v *assistantwire.UILabs) *assistantwire.LabChoice { return &v.TodoDetailLayout }},
	{"verify_drawer", func(v *assistantwire.UILabs) *assistantwire.LabChoice { return &v.VerifyDrawer }},
	{"review_report", func(v *assistantwire.UILabs) *assistantwire.LabChoice { return &v.ReviewReport }},
	{"sidebar_keep_place", func(v *assistantwire.UILabs) *assistantwire.LabChoice { return &v.SidebarKeepPlace }},
	{"code_projects", func(v *assistantwire.UILabs) *assistantwire.LabChoice { return &v.CodeProjects }},
	{"focused_directions", func(v *assistantwire.UILabs) *assistantwire.LabChoice { return &v.FocusedDirections }},
	{"task_detail_tabs", func(v *assistantwire.UILabs) *assistantwire.LabChoice { return &v.TaskDetailTabs }},
	{"rpg_role_icons", func(v *assistantwire.UILabs) *assistantwire.LabChoice { return &v.RPGRoleIcons }},
	mainContextMenu,
	{"hide_leader_view_bar", func(v *assistantwire.UILabs) *assistantwire.LabChoice { return &v.HideLeaderViewBar }}, {"sidebar_derived_click_popover", func(v *assistantwire.UILabs) *assistantwire.LabChoice { return &v.SidebarDerivedClickPopover }},
}

// UILabIDs returns the shared UI preferences advertised by the assistant profile.
func UILabIDs() []string {
	ids := make([]string, len(uiLabFields))
	for i, lab := range uiLabFields {
		ids[i] = lab.id
	}
	return ids
}

// UILabResets distinguishes an explicit null with an expectation from an omitted field.
func UILabResets(raw json.RawMessage, patch assistantwire.UILabs, expected map[string]*bool) map[string]bool {
	var resets map[string]bool
	for _, lab := range uiLabFields {
		if _, ok := expected[lab.id]; ok && *lab.field(&patch) == assistantwire.LabUnset && HasPatchKey(raw, lab.id) {
			if resets == nil {
				resets = make(map[string]bool)
			}
			resets[lab.id] = true
		}
	}
	return resets
}

// OnlyMenu accepts a menu field and its optional preconditions. Check the
// keys, since a null or zero-valued sibling can itself be an edit.
func (fields ProfileFields) OnlyMenu(patch assistantwire.UILabs, expected map[string]*bool, resets map[string]bool) *MenuIntent {
	menu := false
	for key := range fields {
		switch {
		case strings.EqualFold(key, mainContextMenu.id):
			menu = true
		case !strings.EqualFold(key, "expected_ui_labs"):
			return nil
		}
	}
	if !menu {
		return nil
	}
	return new(menuIntent(patch, expected, resets))
}

func menuIntent(patch assistantwire.UILabs, expected map[string]*bool, resets map[string]bool) MenuIntent {
	var want *assistantwire.LabChoice
	if v, ok := expected[mainContextMenu.id]; ok {
		want = new(assistantwire.LabChoiceOf(v))
	}
	return menuPatchIntent(patch.MainContextMenu, resets[mainContextMenu.id], want)
}

// PatchUILabs checks the device's last read inside the settings transaction.
func PatchUILabs(current *assistantwire.UILabs, patch assistantwire.UILabs, expected map[string]*bool, resets map[string]bool) error {
	updated := *current
	for _, lab := range uiLabFields {
		next := *lab.field(&patch)
		if lab == mainContextMenu {
			plan, err := PlanMenu(updated.MainContextMenu, menuIntent(patch, expected, resets))
			if err != nil {
				return err
			}
			plan.Apply(&updated)
			continue
		}
		if next == assistantwire.LabUnset && !resets[lab.id] {
			continue
		}
		field := lab.field(&updated)
		if want, ok := expected[lab.id]; ok && *field != assistantwire.LabChoiceOf(want) {
			return fmt.Errorf("%w: %s setting changed", ErrLabsConflict, lab.id)
		}
		*field = next
	}
	*current = updated
	return nil
}

// UILabsChanged distinguishes an explicit opt-out from an unset preference.
func UILabsChanged(before, after assistantwire.UILabs) bool {
	return before != after
}

// HasPatchKey reports whether top-level JSON object raw contains key, using case-insensitive
// matching to stay consistent with Go's encoding/json struct-field decoding.
func HasPatchKey(raw json.RawMessage, key string) bool {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		return false
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '{' {
		return false
	}
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return false
		}
		k, ok := tok.(string)
		if !ok {
			return false
		}
		if strings.EqualFold(k, key) {
			return true
		}
		if err := skipJSONValue(dec); err != nil {
			return false
		}
	}
	return false
}

func skipJSONValue(dec *json.Decoder) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	delim, ok := tok.(json.Delim)
	if !ok || (delim != '{' && delim != '[') {
		return nil
	}
	depth := 1
	for depth > 0 {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		if d, ok := tok.(json.Delim); ok {
			switch d {
			case '{', '[':
				depth++
			case '}', ']':
				depth--
			}
		}
	}
	return nil
}

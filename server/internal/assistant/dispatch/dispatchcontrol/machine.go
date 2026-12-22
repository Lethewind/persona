package dispatchcontrol

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/nwverse/persona/server/internal/devices"
)

// ResolveWaitMachine keeps existing watch name, alias and device UID resolution.
func ResolveWaitMachine(caller, requested string, canonical func(string) string, known func(string) bool, devs interface{ List() []devices.Summary }, physical any) (string, error) {
	requested = strings.TrimSpace(requested)
	if requested == "" {
		requested = caller
	}
	requested = canonical(requested)
	if requested != "" {
		if known(requested) {
			return requested, nil
		}
	}
	if devs == nil {
		if requested != "" && requested == canonical(caller) {
			return requested, nil
		}
		return "", fmt.Errorf("unknown watch computer %q; omit machine to use the calling Agent's computer", requested)
	}
	available := make([]string, 0)
	for _, m := range devs.List() {
		available = append(available, m.ID)
		if m.Name != "" {
			if m.Name == requested {
				return m.ID, nil
			}
			available = append(available, m.Name)
		}
	}
	if views, ok := physical.(interface{ Views() []devices.View }); ok {
		for _, v := range views.Views() {
			if v.Info.MachineUID != "" && v.Info.MachineUID == requested {
				return v.ID, nil
			}
		}
	}
	sort.Strings(available)
	available = slices.Compact(available)
	if len(available) == 0 {
		return "", fmt.Errorf("unknown watch computer %q; no registered computers are available (omit machine to use the calling Agent's computer)", requested)
	}
	return "", fmt.Errorf("unknown watch computer %q; use a registered computer id or name: %s (or omit machine for the calling Agent's computer)", requested, strings.Join(available, ", "))
}

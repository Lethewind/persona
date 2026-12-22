package classic

import (
	"context"
	"errors"
	"strings"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
)

// CreateSpace opens the workspace on the own server: pane-less work never goes to a named session.
func (h *Host) CreateSpace(ctx context.Context, cwd, label string) (*host.Created, error) {
	return h.CreateSpaceEnv(ctx, cwd, label, nil)
}

func (h *Host) CreateSlot(ctx context.Context, space, cwd, label string) (*host.Created, error) {
	return h.CreateSlotEnv(ctx, space, cwd, label, nil)
}

// CreateSpaceEnv is CreateSpace whose first pane's shell starts with env added (host.EnvLauncher). The label is never
// the home space's (ordinarySpaceLabel): only CreateHomeSpace makes that one.
func (h *Host) CreateSpaceEnv(ctx context.Context, cwd, label string, env []string) (*host.Created, error) {
	if err := h.deps.windowsGuard(ctx, h.c); err != nil {
		return nil, host.Mark(err, host.ErrNotDelivered)
	}
	c, err := h.c.WorkspaceCreate(ctx, cwd, ordinarySpaceLabel(label), env...)
	return FromHerdrCreated("", c), err
}

// CreateHomeSpace makes the home space on the own server: the one workspace labelled homeSpaceLabel (panes_home.go).
func (h *Host) CreateHomeSpace(ctx context.Context, cwd string) (*host.Created, error) {
	if err := h.deps.windowsGuard(ctx, h.c); err != nil {
		return nil, host.Mark(err, host.ErrNotDelivered)
	}
	c, err := h.c.WorkspaceCreate(ctx, cwd, homeSpaceLabel)
	return FromHerdrCreated("", c), err
}

// CreateSlotEnv is CreateSlot whose pane's shell starts with env added (host.EnvLauncher).
func (h *Host) CreateSlotEnv(ctx context.Context, space, cwd, label string, env []string) (*host.Created, error) {
	t, err := h.Target(ctx, space)
	if err != nil {
		return nil, err
	}
	if err := h.deps.windowsGuard(ctx, t.c); err != nil {
		return nil, host.Mark(err, host.ErrNotDelivered)
	}
	c, err := t.c.TabCreate(ctx, t.id, cwd, label, env...)
	return FromHerdrCreated(t.session, c), err
}

func (h *Host) Run(ctx context.Context, pane host.PaneRef, command string) error {
	t, err := h.Target(ctx, pane.ID)
	if err != nil {
		return err
	}
	return t.c.PaneRun(ctx, t.id, command)
}

func (h *Host) NameAgent(ctx context.Context, pane host.PaneRef, name string) error {
	t, err := h.Target(ctx, pane.ID)
	if err != nil {
		return err
	}
	return t.c.AgentRename(ctx, t.id, name)
}

// RenameSpace renames the workspace; a name given with the session in front, as the host shows a named session's
// (SessionLabel), is given to herdr without it. On the own server the home space keeps its label (home_space_rename)
// and no other workspace gets it (ordinarySpaceLabel), so no rename through Persona makes or unmakes the home space
// (panes_home.go).
func (h *Host) RenameSpace(ctx context.Context, space, name string) error {
	t, err := h.Target(ctx, space)
	if err != nil {
		return err
	}
	if t.session != "" {
		name = strings.TrimPrefix(name, t.session+SessionLabelSep)
	} else {
		wss, err := t.c.Workspaces(ctx)
		if err != nil {
			return err
		}
		if home := homeSpaceAmong(h, spacesOf("", wss)); home != "" && home == space {
			return homeSpaceRenameRefused(ctx)
		}
		name = ordinarySpaceLabel(name)
	}
	return t.c.WorkspaceRename(ctx, t.id, name)
}

func (h *Host) RenameSlot(ctx context.Context, slot, name string) error {
	t, err := h.Target(ctx, slot)
	if err != nil {
		return err
	}
	return t.c.TabRename(ctx, t.id, name)
}

// Close closes the pane when its tab is split, else the whole tab. When the panes cannot be counted it closes only the
// pane: herdr closes the tab itself when that was its last pane, and a split tab keeps its other panes (#4873).
//
// A classic herdr workspace refuses to close its only tab ("cannot close the last tab in a workspace",
// tab_close_failed). A start that owns such a workspace must still be reaped, or the failed close stays in
// Node.codexAbandoned and blocks every later start for the same key (#21297): close the whole workspace then.
func (h *Host) Close(ctx context.Context, pane host.PaneRef, space, slot string) error {
	t, ids, err := h.Targets(ctx, pane.ID, space, slot)
	if err != nil {
		return err
	}
	space, slot = ids[0], ids[1]
	panes, err := t.c.TabPanes(ctx, space, slot)
	if err != nil || panes > 1 {
		if err := t.c.PaneClose(ctx, t.id); err != nil && IsLastTabCloseError(err) && space != "" {
			return t.c.WorkspaceClose(ctx, space)
		} else {
			return err
		}
	}
	if err := t.c.TabClose(ctx, slot); err != nil {
		if IsLastTabCloseError(err) && space != "" {
			return t.c.WorkspaceClose(ctx, space)
		}
		return err
	}
	return nil
}

// IsLastTabCloseError reports herdr's refusal to close a workspace's only tab. The code is stable; the message
// fragment guards against a future tab_close_failed with another cause.
func IsLastTabCloseError(err error) bool {
	var he *herdr.Error
	if !errors.As(err, &he) || he.Code != "tab_close_failed" {
		return false
	}
	return strings.Contains(strings.ToLower(he.Message), "last tab")
}

// CloseSlot closes the whole tab, every pane in it.
func (h *Host) CloseSlot(ctx context.Context, slot string) error {
	t, err := h.Target(ctx, slot)
	if err != nil {
		return err
	}
	return t.c.TabClose(ctx, t.id)
}

// Split splits the pane; the new pane keeps the host's kind (herdr panes carry no prefix) and the pane's session.
func (h *Host) Split(ctx context.Context, pane host.PaneRef, direction, cwd string) (host.PaneRef, error) {
	t, err := h.Target(ctx, pane.ID)
	if err != nil {
		return host.PaneRef{}, err
	}
	if err := h.deps.windowsGuard(ctx, t.c); err != nil {
		return host.PaneRef{}, host.Mark(err, host.ErrNotDelivered)
	}
	id, err := t.c.PaneSplit(ctx, t.id, direction, cwd)
	if err != nil {
		return host.PaneRef{}, err
	}
	if id == "" {
		return host.PaneRef{}, errors.New("herdr did not return the new pane")
	}
	return host.PaneRef{Kind: pane.Kind, ID: t.Qualify(id)}, nil
}

// CreateWorktree has herdr check the branch out at path and open it as a workspace grouped under the source one, in
// the source one's session.
func (h *Host) CreateWorktree(ctx context.Context, space, branch, path string) (*host.Created, error) {
	return h.createWorktree(ctx, space, "", "", branch, path)
}

// CreateWorktreeFromMain starts from a linked checkout's main repository with base as the linked checkout's HEAD. A
// fresh layout of the source session decides whether the main checkout has its own workspace; cached layouts are not used.
func (h *Host) CreateWorktreeFromMain(ctx context.Context, space, mainRoot, base, branch, path string) (*host.Created, error) {
	return h.createWorktree(ctx, space, mainRoot, base, branch, path)
}

// CreateWorktreeFromCwd has herdr make the worktree from the repository root itself, on the own server: no workspace
// holds that repository (worktreeCreate), so none is looked for; herdr's workspace still carries the repository.
func (h *Host) CreateWorktreeFromCwd(ctx context.Context, root, branch, path string) (*host.Created, error) {
	if err := h.deps.windowsGuard(ctx, h.c); err != nil {
		return nil, host.Mark(err, host.ErrNotDelivered)
	}
	c, err := h.c.WorktreeCreateFromCwd(ctx, root, branch, path)
	if err != nil {
		return nil, err
	}
	out := FromHerdrCreated("", &c.Created)
	if out.SpaceID == "" {
		return nil, errors.New("herdr did not return the new workspace")
	}
	return out, nil
}

func (h *Host) createWorktree(ctx context.Context, space, mainRoot, base, branch, path string) (*host.Created, error) {
	t, err := h.Target(ctx, space)
	if err != nil {
		return nil, err
	}
	if err := h.deps.windowsGuard(ctx, t.c); err != nil {
		return nil, host.Mark(err, host.ErrNotDelivered)
	}
	space = t.id
	if mainRoot != "" {
		if l, layoutErr := LayoutOf(ctx, t.c, ""); layoutErr == nil {
			for _, s := range l.Spaces {
				if s.Cwd != "" && realPath(s.Cwd) == realPath(mainRoot) {
					space, mainRoot = s.ID, ""
					break
				}
			}
		}
	}
	var c *herdr.WorktreeCreated
	if mainRoot != "" {
		c, err = t.c.WorktreeCreateFromCwd(ctx, mainRoot, branch, path, base)
	} else {
		c, err = t.c.WorktreeCreate(ctx, space, branch, path, base)
	}
	if err != nil {
		return nil, err
	}
	out := FromHerdrCreated(t.session, &c.Created)
	if out.SpaceID == "" {
		return nil, errors.New("herdr did not return the new workspace")
	}
	return out, nil
}

func (h *Host) WorktreesDir(home string) string { return herdr.WorktreesDir(home) }

// worktreeSupport caches whether each herdr binary has `worktree` (herdr 0.9 on Unix).
var WorktreeSupport = &SupportCache{}

func (h *Host) CanWorktree() bool {
	return h.Has(WorktreeSupport, "worktree")
}

func FromHerdrCreated(session string, c *herdr.Created) *host.Created {
	if c == nil {
		return nil
	}
	out := &host.Created{SlotID: herdr.QualifyID(session, c.Tab.ID),
		Pane: host.PaneRef{Kind: host.Herdr, ID: herdr.QualifyID(session, c.RootPane.ID)}}
	if c.Workspace != nil {
		out.SpaceID = herdr.QualifyID(session, c.Workspace.ID)
	}
	return out
}

// ReclaimedPaneGone checks the original server directly. A cached layout
// or a snapshot missing a list cannot retire a saved binding.
func (h *Host) ReclaimedPaneGone(ctx context.Context, pane string) bool {
	target, err := h.Target(ctx, pane)
	if err != nil {
		return false
	}
	snap, err := target.Client().Snapshot(ctx)
	if err != nil || snap.InventoryIncomplete || snap.Panes == nil || snap.Agents == nil {
		return false
	}
	for _, rows := range [][]herdr.Agent{snap.Panes, snap.Agents} {
		for _, a := range rows {
			if a.PaneID == "" || a.PaneID == target.PaneID() {
				return false
			}
		}
	}
	return ctx.Err() == nil
}

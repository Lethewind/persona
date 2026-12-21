package assistant

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/workspaceboard"
)

// The workspace board (docs/web/workspace-board.md) is the manager's: its cards bind a computer's code directory, and
// only the manager reaches the computers (devices.go). Its routes are assistantwire's boardRoutes, relayed by the hub
// (503 assistant_offline while the manager is away); its events (workspace_board, workspace_board_settings) go to
// the apps as they are (ws.broadcast).

// A separate store capability keeps older/test stores explicit: board writes never fall back to memory.
type workspaceBoardStore interface {
	WorkspaceBoard(context.Context) (workspaceboard.State, error)
	SaveWorkspaceBoard(context.Context, int64, workspaceboard.State) (workspaceboard.State, error)
	ListWorkspaceSnapshots(context.Context) ([]db.WorkspaceSnapshotRow, error)
	SaveWorkspaceSnapshot(context.Context, string, json.RawMessage) error
}

// boardBook admits one catalog refresh at a time without holding a lock during node IO.
type boardBook struct {
	discoverMu      sync.Mutex
	discovery       *workspaceDiscovery
	discoveryErrors []workspaceDiscoveryError
	mutateMu        sync.Mutex
}

type workspaceDiscovery struct {
	done     chan struct{}
	response map[string]any
	err      error
}

func (s *Service) workspaceBoardRoutes() {
	s.handle("GET /api/v1/workspace-board", s.getWorkspaceBoard)
	s.handle("POST /api/v1/workspace-board", s.mutateWorkspaceBoard)
	s.handle("GET /api/v1/workspace-board/activity", s.getWorkspaceBoardActivity)
	s.handle("GET /api/v1/workspace-board/activity/{revision}", s.getWorkspaceBoardActivityDetail)
	s.handle("GET /api/v1/workspaces", s.getWorkspaces)
	s.workspaceBoardSettingsRoutes()
}

func (s *Service) boardStore(w http.ResponseWriter) workspaceBoardStore {
	st, ok := s.store().(workspaceBoardStore)
	if !ok || st == nil {
		apierr.WriteCode(w, 503, "not_supported", i18n.Err("hub-workspace_board.err_no_store"))
		return nil
	}
	return st
}

// boardMachine is a computer as the board needs it: its routable id and whether its node is connected.
type boardMachine struct {
	ID     string
	Online bool
}

// boardMachines are the computers the devices carry.
func (s *Service) boardMachines() []boardMachine {
	if s.devs == nil {
		return nil
	}
	var out []boardMachine
	for _, d := range s.devs.List() {
		out = append(out, boardMachine{ID: d.ID, Online: d.Online})
	}
	return out
}

// boardMachineOf is the computer id names (an id another one absorbed: that one); false when there is none.
func (s *Service) boardMachineOf(id string) (boardMachine, bool) {
	if s.devs == nil || id == "" || !s.devs.Has(id) {
		return boardMachine{}, false
	}
	canon := s.devs.Canonical(id)
	for _, m := range s.boardMachines() {
		if m.ID == canon {
			return m, true
		}
	}
	return boardMachine{}, false
}

func (s *Service) boardMachineOnline(id string) bool {
	m, ok := s.boardMachineOf(id)
	return ok && m.Online
}

func (s *Service) effectiveBoardMachine(id string) string {
	if m, ok := s.boardMachineOf(id); ok {
		return m.ID
	}
	return id
}

// Fleet aliases can be absorbed after a card was bound. Project current routing
// identities without rewriting durable card bindings or merging their workflow state.
func (s *Service) presentBoard(state workspaceboard.State) workspaceboard.State {
	state.Cards = append([]workspaceboard.Card{}, state.Cards...)
	for i := range state.Cards {
		c := &state.Cards[i]
		machine := s.effectiveBoardMachine(c.MachineID)
		if machine != c.MachineID {
			ws := qualifyWorkspace(machine, proto.Workspace{ID: c.WorkspaceID, Source: c.Source, SourceID: c.SourceID, Cwd: c.Cwd})
			c.MachineID, c.WorkspaceID = machine, ws.ID
		}
	}
	return state
}

func (s *Service) writeBoard(w http.ResponseWriter, r *http.Request, state workspaceboard.State) {
	_, activity := s.store().(workspaceBoardActivityStore)
	apierr.WriteJSON(w, struct {
		workspaceboard.State
		CanWrite   bool `json:"can_write"`
		BatchCards bool `json:"batch_cards"`
		Activity   bool `json:"activity"`
	}{s.presentBoard(state), fullRole(r), true, activity})
}

func (s *Service) getWorkspaceBoard(w http.ResponseWriter, r *http.Request) {
	store := s.boardStore(w)
	if store == nil {
		return
	}
	state, err := store.WorkspaceBoard(r.Context())
	if err != nil {
		apierr.Write(w, 503, err)
		return
	}
	s.writeBoard(w, r, state)
}

func (s *Service) mutateWorkspaceBoard(w http.ResponseWriter, r *http.Request) {
	if !fullRole(r) {
		apierr.Write(w, 403, i18n.Err("hub-workspace_board.err_readonly"))
		return
	}
	store := s.boardStore(w)
	if store == nil {
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4<<20))
	var fields map[string]json.RawMessage
	if err != nil || json.Unmarshal(body, &fields) != nil || fields["revision"] == nil || strings.TrimSpace(string(fields["revision"])) == "null" {
		writeBodyErr(w, err, i18n.Err("hub-workspace_board.err_bad_request"))
		return
	}
	var op workspaceboard.Mutation
	dec := json.NewDecoder(strings.NewReader(string(body)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&op); err != nil {
		apierr.Write(w, 400, err)
		return
	}
	// Keep single-card writes at their original bound. Batches can include up to
	// 1000 card IDs, column IDs and anchors, each bounded by the domain model.
	if op.Action != "batch_cards" && len(body) > 64<<10 {
		writeBodyErr(w, &http.MaxBytesError{Limit: 64 << 10}, nil)
		return
	}
	if op.Action == "batch_cards" {
		for key := range fields {
			if key != "revision" && key != "action" && key != "changes" {
				apierr.Write(w, 400, workspaceboard.ErrInvalid)
				return
			}
		}
	} else if _, hasChanges := fields["changes"]; hasChanges {
		apierr.Write(w, 400, workspaceboard.ErrInvalid)
		return
	}
	// Serialize the revision check with node-side project and directory creation.
	// Two requests at one revision must not both create before one board save loses.
	s.board.mutateMu.Lock()
	defer s.board.mutateMu.Unlock()
	state, err := store.WorkspaceBoard(r.Context())
	if err != nil {
		apierr.Write(w, 503, err)
		return
	}
	if state.Revision != op.Revision {
		apierr.WriteCode(w, 409, "conflict", db.ErrWorkspaceBoardConflict)
		return
	}
	creating := op.CreateDirectory || op.DesktopApp != ""
	if creating {
		// Validate the board change before a node can create anything. A later
		// conflict retains the directory and project, and a retry reuses them.
		if err := validateBoardProject(state, op); err != nil {
			apierr.Write(w, 400, err)
			return
		}
	}
	switch op.Action {
	case "add_card":
		var boundDirectories []string
		for _, card := range state.Cards {
			if s.effectiveBoardMachine(card.MachineID) == s.effectiveBoardMachine(op.MachineID) {
				boundDirectories = append(boundDirectories, card.Cwd)
			}
		}
		if err := s.resolveBoardCard(r.Context(), &op, boundDirectories...); err != nil {
			apierr.Write(w, 400, err)
			return
		}
		for _, card := range state.Cards {
			if s.effectiveBoardMachine(card.MachineID) == op.MachineID && workspaceboard.CwdKey(card.Cwd) == workspaceboard.CwdKey(op.Cwd) {
				apierr.Write(w, 400, i18n.Err("hub-workspace_board.err_already_bound"))
				return
			}
		}
		op.ID = "card_" + randomHex(12)
	case "add_column":
		op.ID = "col_" + randomHex(8)
	}
	next, err := workspaceboard.Apply(state, op)
	if err != nil {
		apierr.Write(w, 400, err)
		return
	}
	saved, err := store.SaveWorkspaceBoard(r.Context(), op.Revision, next)
	if errors.Is(err, db.ErrWorkspaceBoardConflict) {
		apierr.WriteCode(w, 409, "conflict", err)
		return
	}
	if err != nil {
		apierr.Write(w, 503, err)
		return
	}
	s.event(r.Context(), map[string]any{"type": "workspace_board", "revision": saved.Revision})
	s.writeBoard(w, r, saved)
}

// Only the node can resolve a directory on its filesystem; the HTTP caller cannot forge discovery metadata.
func (s *Service) resolveBoardCard(ctx context.Context, op *workspaceboard.Mutation, boundDirectories ...string) error {
	m, ok := s.boardMachineOf(op.MachineID)
	if !ok {
		return i18n.Err("hub-workspace_board.err_unknown_machine")
	}
	if !s.boardMachineOnline(m.ID) {
		return i18n.Err("hub-workspace_board.err_offline")
	}
	op.MachineID = m.ID
	timeout := 12 * time.Second
	if op.CreateDirectory || op.DesktopApp != "" {
		timeout = 45 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var selected *proto.Workspace
	if op.WorkspaceID != "" {
		sessions, _ := s.boardSessions(m.ID)
		for _, session := range sessions {
			candidate := session.workspace(m.ID)
			if candidate.Cwd != "" && candidate.ID == op.WorkspaceID {
				selected = &candidate
				break
			}
		}
		if selected == nil {
			var found proto.WorkspacesResponse
			if err := s.nodeCall(ctx, m.ID, "workspaces.list", map[string]any{}, &found); err != nil {
				return i18n.Err("hub-workspace_board.err_list_failed", i18n.Args{"error": err.Error()})
			}
			for _, item := range found.Workspaces {
				candidate := qualifyWorkspace(m.ID, item)
				if candidate.ID == op.WorkspaceID {
					selected = &candidate
					break
				}
			}
		}
		if selected == nil {
			return i18n.Err("hub-workspace_board.err_changed")
		}
		if selected.Cwd == "" {
			return i18n.Err("hub-workspace_board.err_no_directory")
		}
		op.Cwd = selected.Cwd
	}

	if strings.TrimSpace(op.Cwd) == "" {
		return i18n.Err("hub-workspace_board.err_pick_directory")
	}
	var resolved proto.Workspace
	method := "workspace.resolve"
	params := map[string]any{"path": op.Cwd}
	if op.CreateDirectory || op.DesktopApp != "" {
		method = "workspace.create"
		params["bound_directories"] = boundDirectories
		title := strings.TrimSpace(*op.Title)
		key := sha256.Sum256([]byte(m.ID + "\x00" + workspaceboard.CwdKey(op.Cwd) + "\x00" + title + "\x00" + op.DesktopApp))
		params["name"], params["desktop_app"] = title, op.DesktopApp
		params["create_directory"], params["idempotency_key"] = op.CreateDirectory, "persona-project-"+hex.EncodeToString(key[:])
	}
	if err := s.nodeCall(ctx, m.ID, method, params, &resolved); err != nil {
		return i18n.Err("hub-workspace_board.err_resolve_failed", i18n.Args{"error": err.Error()})
	}
	if resolved.Cwd == "" || !resolved.Available {
		return i18n.Err("hub-workspace_board.err_resolve_empty")
	}
	if selected != nil {
		op.Source, op.SourceID, op.Branch = selected.Source, selected.SourceID, selected.Branch
		op.WorkspaceID = selected.ID
	} else {
		resolved = qualifyWorkspace(m.ID, resolved)
		op.Source, op.SourceID, op.Branch = resolved.Source, resolved.SourceID, resolved.Branch
		op.WorkspaceID = resolved.ID
	}
	op.Cwd = resolved.Cwd
	if op.Title == nil || strings.TrimSpace(*op.Title) == "" {
		title := resolved.Title
		if selected != nil {
			title = selected.Title
		}
		op.Title = &title
	}
	return nil
}

func validateBoardProject(state workspaceboard.State, op workspaceboard.Mutation) error {
	if op.Action != "add_card" || op.WorkspaceID != "" || op.Title == nil {
		return i18n.Err("hub-workspace_board.err_project_binding")
	}
	if op.DesktopApp != "" && op.DesktopApp != "codex_app" && op.DesktopApp != "claude_desktop" {
		return i18n.Err("hub-workspace_board.err_desktop_application")
	}
	if strings.TrimSpace(op.Cwd) == "" {
		return i18n.Err("hub-workspace_board.err_project_directory")
	}
	// Apply checks the title, destination column and capacity before filesystem
	// work. Discovery fields below are placeholders; the node supplies the real ones.
	op.ID, op.WorkspaceID, op.Source = "validation_"+randomHex(12), "validation", "directory"
	op.Cwd = "/persona-project-validation/" + op.ID
	_, err := workspaceboard.Apply(state, op)
	return err
}

func qualifyWorkspace(machine string, w proto.Workspace) proto.Workspace {
	return workspaceboard.Qualify(machine, w)
}

type sessionDirectory struct {
	cwd   string
	title string
}

// boardSessions projects the first session naming each directory. Keep only
// the fields used by workspace discovery while walking the device inventory.
func (s *Service) boardSessions(machine string) ([]sessionDirectory, int) {
	named := map[string]bool{}
	var dirs []sessionDirectory
	_, listed := s.nodeSessionsWhere(machine, func(sess *proto.Session) bool {
		dir := cmp.Or(sess.WorkspaceCwd, sess.Cwd)
		if dir == "" || named[dir] {
			return false
		}
		named[dir] = true
		if !identity.IsGoSuiteScratch(dir) {
			dirs = append(dirs, sessionDirectory{cwd: workspaceboard.Directory(dir), title: cmp.Or(sess.SpaceName, sess.Cwd)})
		}
		return false // the projection above is all we need from this session
	})
	return dirs, listed
}

func (d sessionDirectory) workspace(machine string) proto.Workspace {
	return qualifyWorkspace(machine, proto.Workspace{Source: "session-directory", SourceID: d.cwd, Title: d.title, Cwd: d.cwd})
}

type workspaceDiscoveryError struct {
	MachineID string `json:"machine_id"`
	Error     string `json:"error"`
}

// getWorkspaces serves persisted catalogs while one bounded refresh runs independently
// of the requesting client. Cold callers share that refresh instead of queueing node IO.
func (s *Service) getWorkspaces(w http.ResponseWriter, r *http.Request) {
	store := s.boardStore(w)
	if store == nil {
		return
	}
	cached, err := store.ListWorkspaceSnapshots(r.Context())
	if err != nil {
		apierr.Write(w, 503, err)
		return
	}
	fresh := r.URL.Query().Get("fresh") == "1"
	waitCtx := r.Context()
	var fallback map[string]any
	if fresh {
		var cancel context.CancelFunc
		waitCtx, cancel = context.WithTimeout(waitCtx, 1500*time.Millisecond)
		defer cancel()
		fallback, err = s.workspaceCatalog(r, store, true)
		if err != nil {
			apierr.Write(w, 503, err)
			return
		}
	}
	writeStale := func() {
		if r.Context().Err() == nil {
			fallback["stale"] = true
			apierr.WriteJSON(w, fallback)
		}
	}
	s.board.discoverMu.Lock()
	flight := s.board.discovery
	if fresh && flight != nil {
		// An earlier poll may already have read the host before the mutation.
		// Drain it before starting (or sharing) a read admitted after this request.
		s.board.discoverMu.Unlock()
		select {
		case <-flight.done:
		case <-waitCtx.Done():
			writeStale()
			return
		}
		s.board.discoverMu.Lock()
		flight = s.board.discovery
	}
	if flight == nil {
		flight = &workspaceDiscovery{done: make(chan struct{})}
		s.board.discovery = flight
		ctx, cancel := context.WithTimeout(s.runCtx(), 2*time.Second)
		refresh := r.Clone(ctx)
		go func() {
			defer cancel()
			flight.response, flight.err = s.workspaceCatalog(refresh, store, false)
			s.board.discoverMu.Lock()
			s.board.discovery = nil
			if flight.response != nil {
				s.board.discoveryErrors, _ = flight.response["errors"].([]workspaceDiscoveryError)
			}
			close(flight.done)
			s.board.discoverMu.Unlock()
		}()
	}
	s.board.discoverMu.Unlock()
	var response map[string]any
	if fresh || len(cached) == 0 {
		select {
		case <-flight.done:
			response, err = flight.response, flight.err
			if fresh {
				if err != nil || response == nil {
					writeStale()
					return
				}
				response = maps.Clone(response)
				failures, _ := response["errors"].([]workspaceDiscoveryError)
				response["stale"] = len(failures) != 0
			}
		case <-waitCtx.Done():
			if fresh {
				writeStale()
			}
			return
		}
	} else {
		response, err = s.workspaceCatalog(r, store, true)
	}
	if err != nil {
		apierr.Write(w, 503, err)
		return
	}
	apierr.WriteJSON(w, response)
}

func (s *Service) workspaceCatalog(r *http.Request, store workspaceBoardStore, cachedOnly bool) (map[string]any, error) {
	l := s.requestLang(r)
	cached, err := store.ListWorkspaceSnapshots(r.Context())
	if err != nil {
		return nil, err
	}
	// Keep the newest raw snapshot per effective machine. Decode and qualify it only when discovery needs a fallback.
	byMachine := map[string]db.WorkspaceSnapshotRow{}
	for _, row := range cached {
		machine := s.effectiveBoardMachine(row.MachineID)
		if previous, ok := byMachine[machine]; ok {
			// Windows can stamp successive snapshots with the same clock value.
			// On a tie, the current machine's catalog supersedes an absorbed alias.
			if row.UpdatedAt.Before(previous.UpdatedAt) || (row.UpdatedAt.Equal(previous.UpdatedAt) && (previous.MachineID == machine || row.MachineID != machine)) {
				continue
			}
		}
		byMachine[machine] = row
	}
	state, err := store.WorkspaceBoard(r.Context())
	if err != nil {
		return nil, err
	}
	state = s.presentBoard(state)
	type discovered struct {
		machine      boardMachine
		workspaces   []proto.Workspace
		err          error
		at           time.Time
		directories  map[string]bool
		sessions     []sessionDirectory
		listed       int
		sourceErrors []proto.WorkspaceSourceError
	}
	machines := s.boardMachines()
	results := make(chan discovered, len(machines))
	for _, m := range machines {
		go func(m boardMachine) {
			v := discovered{machine: m, at: time.Now().UTC()}
			v.sessions, v.listed = s.boardSessions(m.ID)
			if cachedOnly || !s.boardMachineOnline(m.ID) {
				results <- v
				return
			}
			ctx, cancel := context.WithTimeout(r.Context(), time.Second)
			defer cancel()
			var paths []string
			var response proto.WorkspacesResponse
			v.err = s.nodeCall(ctx, m.ID, "workspaces.list", map[string]any{}, &response)
			v.sourceErrors = response.Errors
			if v.err == nil {
				v.workspaces = make([]proto.Workspace, 0, len(response.Workspaces))
				for _, item := range response.Workspaces {
					if identity.IsGoSuiteScratch(item.Cwd) {
						continue
					}
					item = qualifyWorkspace(m.ID, item)
					item.Online = true
					item.LastSeen = v.at.Format(time.RFC3339Nano)
					v.workspaces = append(v.workspaces, item)
					if item.Available && item.Cwd != "" {
						paths = append(paths, item.Cwd)
					}
				}
			}
			for _, session := range v.sessions {
				paths = append(paths, session.cwd)
			}
			for _, c := range state.Cards {
				if c.MachineID == m.ID {
					paths = append(paths, c.Cwd)
				}
			}
			// Check availability on the owning computer. A connected node may hold stale
			// engine workspaces and session metadata for directories that are gone.
			slices.Sort(paths)
			paths = slices.Compact(paths)
			v.directories = map[string]bool{}
			for start := 0; start < len(paths); start += 200 {
				end := min(start+200, len(paths))
				var stats struct {
					Stats []struct {
						Path string `json:"path"`
						Kind string `json:"kind"`
					} `json:"stats"`
				}
				if err := s.nodeCall(ctx, m.ID, "fs.stat", map[string]any{"paths": paths[start:end]}, &stats); err != nil {
					break
				}
				for _, st := range stats.Stats {
					v.directories[workspaceboard.CwdKey(st.Path)] = st.Kind == "dir"
				}
			}
			results <- v
		}(m)
	}
	out := []proto.Workspace{}
	errs := []workspaceDiscoveryError{}
	if cachedOnly {
		s.board.discoverMu.Lock()
		errs = append(errs, s.board.discoveryErrors...)
		s.board.discoverMu.Unlock()
	}
	known := map[string]bool{}
	for range machines {
		result := <-results
		m := result.machine
		online := s.boardMachineOnline(m.ID)
		entries := result.workspaces
		if entries == nil {
			if old, ok := byMachine[m.ID]; ok {
				if err := json.Unmarshal(old.Data, &entries); err != nil {
					errs = append(errs, workspaceDiscoveryError{m.ID, i18n.T(l, "hub-workspace_board.err_snapshot_read")})
				} else {
					for i := range entries {
						entries[i] = qualifyWorkspace(m.ID, entries[i])
					}
				}
			}
		}
		if cachedOnly {
			result.directories = map[string]bool{}
			for _, item := range entries {
				key := workspaceboard.CwdKey(item.Cwd)
				result.directories[key] = result.directories[key] || item.Available
			}
		}
		kept := map[string]bool{} // the rows of a source that failed this time, kept from the snapshot
		if len(result.sourceErrors) > 0 {
			failed := map[string]bool{}
			present := map[string]bool{}
			for _, item := range entries {
				present[item.ID] = true
			}
			for _, failure := range result.sourceErrors {
				failed[failure.Source] = true
				errs = append(errs, workspaceDiscoveryError{m.ID, failure.Source + ": " + failure.Error})
			}
			if old, ok := byMachine[m.ID]; ok {
				var previous []proto.Workspace
				if json.Unmarshal(old.Data, &previous) == nil {
					for _, item := range previous {
						item = qualifyWorkspace(m.ID, item)
						if failed[item.Source] && !present[item.ID] {
							item.Available = false
							entries = append(entries, item)
							kept[item.ID] = true
						}
					}
				}
			}
		}
		// Old snapshots can still contain scratch entries from before discovery skipped them.
		entries = slices.DeleteFunc(entries, func(item proto.Workspace) bool { return identity.IsGoSuiteScratch(item.Cwd) })
		for i := range entries {
			item := &entries[i]
			item.Online = online
			exists, checked := result.directories[workspaceboard.CwdKey(item.Cwd)]
			if item.Source == "session-directory" {
				if !online || (checked && !exists) {
					item.Available = false
				} else if checked {
					item.Available = true
					if !cachedOnly {
						item.LastSeen = result.at.Format(time.RFC3339Nano)
					}
				} else if result.err != nil {
					item.Available = false
				}
			} else if result.err != nil || !online || (checked && !exists) {
				item.Available = false
			}
		}
		if result.err != nil {
			errs = append(errs, workspaceDiscoveryError{m.ID, i18n.Localize(result.err, l)})
		}
		containsDirectory := func(cwd string) bool {
			for _, item := range entries {
				if workspaceboard.CwdKey(item.Cwd) == workspaceboard.CwdKey(cwd) {
					return true
				}
			}
			return false
		}
		var previousByCwd map[string]proto.Workspace
		previousFor := func(cwd string) (proto.Workspace, bool) {
			if previousByCwd == nil {
				previousByCwd = map[string]proto.Workspace{}
				if old, ok := byMachine[m.ID]; ok {
					var previous []proto.Workspace
					if json.Unmarshal(old.Data, &previous) == nil {
						for _, item := range previous {
							item = qualifyWorkspace(m.ID, item)
							key := workspaceboard.CwdKey(item.Cwd)
							if prev, seen := previousByCwd[key]; !seen || (item.Available && !prev.Available) {
								previousByCwd[key] = item
							}
						}
					}
				}
			}
			item, ok := previousByCwd[workspaceboard.CwdKey(cwd)]
			return item, ok
		}
		for _, session := range result.sessions {
			cwd := session.cwd
			if containsDirectory(cwd) {
				continue
			}
			item := session.workspace(m.ID)
			exists, checked := result.directories[workspaceboard.CwdKey(cwd)]
			item.Online = online
			if online && exists {
				item.Available = true
				if !cachedOnly {
					item.LastSeen = result.at.Format(time.RFC3339Nano)
				}
			} else if !cachedOnly && online && !checked && result.err == nil {
				if prev, ok := previousFor(cwd); ok {
					item.Available = prev.Available
					item.LastSeen = prev.LastSeen
				}
				// History alone cannot establish that a directory still exists.
			}
			entries = append(entries, item)
		}
		for _, card := range state.Cards {
			if card.MachineID != m.ID || containsDirectory(card.Cwd) {
				continue
			}
			item := proto.Workspace{ID: card.WorkspaceID, MachineID: card.MachineID, Source: card.Source, SourceID: card.SourceID, Title: card.Title, Cwd: card.Cwd, Branch: card.Branch, Online: online}
			if !cachedOnly && online && result.err == nil {
				if _, checked := result.directories[workspaceboard.CwdKey(card.Cwd)]; !checked {
					if prev, ok := previousFor(card.Cwd); ok {
						item.Available = prev.Available
						item.LastSeen = prev.LastSeen
					}
				}
			}
			entries = append(entries, item)
		}
		for i := range entries {
			for _, card := range state.Cards {
				if card.MachineID == m.ID && workspaceboard.CwdKey(card.Cwd) == workspaceboard.CwdKey(entries[i].Cwd) {
					exists, checked := result.directories[workspaceboard.CwdKey(card.Cwd)]
					if !online {
						entries[i].Available = false
					} else if checked {
						entries[i].Available = exists
						if exists && !cachedOnly {
							entries[i].LastSeen = result.at.Format(time.RFC3339Nano)
						}
					}
					break
				}
			}
		}
		workspaceboard.NumberNativePins(entries, kept)
		// Persist the merged directory catalog, not only spaces that still have a host terminal.
		if !cachedOnly && online && (result.err == nil || result.listed > 0) {
			raw, _ := json.Marshal(entries)
			if err := store.SaveWorkspaceSnapshot(r.Context(), m.ID, raw); err != nil {
				errs = append(errs, workspaceDiscoveryError{m.ID, i18n.T(l, "hub-workspace_board.err_snapshot_save")})
			}
		}
		for _, item := range entries {
			if !known[item.ID] {
				known[item.ID] = true
				out = append(out, item)
			}
		}
	}
	for _, card := range state.Cards {
		found := false
		for _, item := range out {
			if item.MachineID == card.MachineID && workspaceboard.CwdKey(item.Cwd) == workspaceboard.CwdKey(card.Cwd) {
				found = true
				break
			}
		}
		if !found {
			out = append(out, proto.Workspace{ID: card.WorkspaceID, MachineID: card.MachineID, Source: card.Source, SourceID: card.SourceID, Title: card.Title, Cwd: card.Cwd, Branch: card.Branch})
		}
	}
	// Decorate hidden_by_directory on the response only (after snapshots are persisted), so enabling, disabling or
	// removing a hidden_agent_dirs rule takes effect immediately without leaving stale flags in workspace_snapshots.
	if s.agentDirs != nil {
		matchers := map[string]func(string) bool{}
		for i := range out {
			mid := out[i].MachineID
			match, seen := matchers[mid]
			if !seen {
				match = s.workspaceDirHidden(r.Context(), mid)
				matchers[mid] = match
			}
			out[i].HiddenByDirectory = match != nil && match(out[i].Cwd)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].MachineID != out[j].MachineID {
			return out[i].MachineID < out[j].MachineID
		}
		return out[i].ID < out[j].ID
	})
	return map[string]any{"workspaces": out, "errors": errs}, nil
}

// requestLang is the language the request asked for (the hub's relay passes Accept-Language on), else the user's.
func (s *Service) requestLang(r *http.Request) i18n.Lang {
	if l := i18n.From(r.Context()); l != "" {
		return l
	}
	return i18n.FromRequest(r).Or(s.lang(r.Context()))
}

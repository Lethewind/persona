package node

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexhooks"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/machineops/doctor"
	"github.com/nwverse/persona/server/internal/nodeclient"
)

// Node-coupled Codex hook check/fix wiring. The pure hooks.json validation lives
// in machineops/doctor (CodexHooksFileIssues); this file owns the Codex registry,
// remote app-servers and the bounded home index probe.

const codexHooksCheckName = doctor.CodexHooksCheckName

// The check is optional only when no Codex home is discovered. Doctor never installs or trusts hooks.
func (n *Node) codexHooksCheckIn(ctx context.Context, lang i18n.Lang) (DoctorCheck, bool) {
	homes := n.codexInventory().Homes
	var remotes []*codexRemote
	if r := n.codices; r != nil {
		r.mu.Lock()
		for _, c := range r.remotes {
			remotes = append(remotes, c)
			if !slices.Contains(homes, c.spec.Home) {
				homes = append(homes, c.spec.Home)
			}
		}
		r.mu.Unlock()
	}
	c := DoctorCheck{Name: codexHooksCheckName, Status: DoctorOK, Items: []string{}}
	localOnly := len(homes) == 0
	if localOnly {
		homes = []string{n.codexHome()}
	}
	installed := map[string]bool{}
	slices.Sort(homes)
	for _, home := range homes {
		present, hasHooks := true, false
		issues, ok := codexHookHomes.probe(home, time.Now().Add(codexHomeScanWait), func() []string {
			if localOnly {
				if st, err := os.Stat(home); os.IsNotExist(err) || err == nil && !st.IsDir() {
					present = false
					return nil
				}
			}
			return doctor.CodexHooksFileIssues(home, lang, &hasHooks)
		})
		if !ok {
			issues = []string{i18n.T(lang, "node-doctor.codex_hooks_missing", i18n.Args{"path": filepath.Join(home, "hooks.json")})}
		} else if !present {
			return c, false
		} else {
			installed[home] = hasHooks
		}
		c.Items = append(c.Items, issues...)
	}
	ctx, cancel := context.WithTimeout(ctx, doctorDialTimeout)
	defer cancel()
	for _, remote := range remotes {
		entries, err := remote.codexHooksTrust(ctx)
		if err != nil {
			c.Items = append(c.Items, i18n.T(lang, "node-doctor.codex_hooks_unanswered", i18n.Args{"path": filepath.Join(remote.spec.Home, "hooks.json")}))
		} else if entries != nil {
			home := remote.spec.Home
			issues, _ := codexHookHomes.probe(home, time.Now().Add(codexHomeScanWait), func() []string {
				return codexhooks.TrustIssues(entries, home, lang, installed[home])
			})
			c.Items = append(c.Items, issues...)
		}
	}
	c.Detail = i18n.T(lang, "node-doctor.codex_hooks_ok")
	if len(c.Items) > 0 {
		c.Status = DoctorWarn
		c.Detail = i18n.T(lang, "node-doctor.codex_hooks_warn")
		c.Hint = i18n.T(lang, "node-doctor.codex_hooks_hint")
	}
	slices.Sort(c.Items)
	c.Items = slices.Compact(c.Items)
	return c, true
}

// Retain a local read-only fallback when the resident node is absent or predates this check.
func codexHooksCheckFromNode(sock, home string) func(context.Context, i18n.Lang) (DoctorCheck, bool) {
	return func(ctx context.Context, lang i18n.Lang) (DoctorCheck, bool) {
		if _, err := os.Stat(sock); err == nil {
			dctx, cancel := context.WithTimeout(ctx, doctorDialTimeout)
			defer cancel()
			if line, err := nodeclient.DialAt(dctx, sock, sockRequest{Kind: "codex_hooks", Locale: string(lang)}); err == nil {
				var c DoctorCheck
				if json.Unmarshal(line, &c) == nil && c.Name == codexHooksCheckName {
					return c, true
				}
			}
		}
		return (&Node{home: home}).codexHooksCheckIn(ctx, lang)
	}
}

// fixCodexHooks repairs Persona's async-only observation hooks in discovered Codex homes (stripping any legacy
// Persona PermissionRequest hook). It never auto-approves Codex trust.
func (n *Node) fixCodexHooks(_ context.Context) (bool, error) {
	if n.sessionScope != nil || n.dir == "" || n.bin == "" {
		return false, nil
	}
	homes := n.codexInventory().Homes
	if r := n.codices; r != nil {
		r.mu.Lock()
		for _, c := range r.remotes {
			if !slices.Contains(homes, c.spec.Home) {
				homes = append(homes, c.spec.Home)
			}
		}
		r.mu.Unlock()
	}
	if len(homes) == 0 {
		h := n.codexHome()
		if st, err := os.Stat(h); err != nil || !st.IsDir() {
			return false, nil
		}
		homes = []string{h}
	}
	return fixCodexHooksInHomes(homes, n.dir, n.bin)
}

func codexHooksFixFor(home, dir, bin string) func(context.Context) (bool, error) {
	return func(ctx context.Context) (bool, error) {
		return (&Node{home: home, dir: dir, bin: bin}).fixCodexHooks(ctx)
	}
}

func fixCodexHooksInHomes(homes []string, dir, bin string) (bool, error) {
	if dir == "" || bin == "" || !codexHookBinary(bin) {
		return false, nil
	}
	command := codexHookCommandLine(dir, bin)
	fixedAny := false
	for _, home := range homes {
		res, ok := codexHookHomes.probe(home, time.Now().Add(codexHomeScanWait), func() []string {
			path := filepath.Join(home, "hooks.json")
			if real, err := filepath.EvalSymlinks(path); err == nil {
				path = real
			}
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				return nil
			}
			changed, err := installCodexHooks(path, command)
			if err == nil && changed {
				return []string{"changed"}
			}
			return nil
		})
		if ok && len(res) > 0 {
			fixedAny = true
		}
	}
	return fixedAny, nil
}

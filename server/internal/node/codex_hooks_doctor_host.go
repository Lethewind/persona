package node

import (
	"context"
	"os"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhooks"
	"github.com/nwverse/persona/server/internal/node/machineops/doctor"
)

type codexHookRemote struct{ remote *codexRemote }

func (r codexHookRemote) Home() string { return r.remote.spec.Home }

func (r codexHookRemote) Trust(ctx context.Context) ([]codexhooks.HooksListEntry, error) {
	return r.remote.codexHooksTrust(ctx)
}

type codexHookSource struct{ n *Node }

func (s codexHookSource) Homes() []string {
	homes := s.n.codexInventory().Homes
	if r := s.n.codices; r != nil {
		r.mu.Lock()
		defer r.mu.Unlock()
		for _, remote := range r.remotes {
			if !slices.Contains(homes, remote.spec.Home) {
				homes = append(homes, remote.spec.Home)
			}
		}
	}
	return homes
}

func (s codexHookSource) Remotes() []doctor.HomeRemote {
	if s.n.codices == nil {
		return nil
	}
	s.n.codices.mu.Lock()
	defer s.n.codices.mu.Unlock()
	out := make([]doctor.HomeRemote, 0, len(s.n.codices.remotes))
	for _, remote := range s.n.codices.remotes {
		out = append(out, codexHookRemote{remote: remote})
	}
	return out
}

func (s codexHookSource) DefaultHome() string { return s.n.codexHome() }

func (s codexHookSource) Probe(home string, deadline time.Time, read func() []string) ([]string, bool) {
	return codexHookHomes.Probe(home, deadline, read)
}

func (n *Node) fixCodexHooks(_ context.Context) (bool, error) {
	if n.sessionScope != nil || n.dir == "" || n.bin == "" {
		return false, nil
	}
	source := codexHookSource{n: n}
	homes := source.Homes()
	if len(homes) == 0 {
		home := n.codexHome()
		if st, err := os.Stat(home); err != nil || !st.IsDir() {
			return false, nil
		}
		homes = []string{home}
	}
	return doctor.FixHooks(homes, n.home, n.dir, n.bin, source.Probe)
}

func codexHooksCheckFromNode(sock, home string) func(context.Context, i18n.Lang) (doctor.Check, bool) {
	source := codexHookSource{n: &Node{home: home}}
	return doctor.CodexHooksCheckFromNode(sock, home, source)
}

func codexHooksFixFor(home, dir, bin string) func(context.Context) (bool, error) {
	return func(_ context.Context) (bool, error) {
		source := codexHookSource{n: &Node{home: home, dir: dir, bin: bin}}
		homes := source.Homes()
		if len(homes) == 0 {
			if st, err := os.Stat(source.DefaultHome()); err != nil || !st.IsDir() {
				return false, nil
			}
			homes = []string{source.DefaultHome()}
		}
		return doctor.FixHooks(homes, home, dir, bin, source.Probe)
	}
}
